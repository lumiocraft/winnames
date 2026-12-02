package agent

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/lumiocraft/classload/internal/check"
	"github.com/lumiocraft/classload/internal/check/ai"
	"github.com/lumiocraft/classload/internal/check/testsrv"
)

// autoProbePlan derives a valid probe plan from the prompt's datum lines:
// the first listed probe for each finding.
func autoProbePlan(user string) string {
	var b strings.Builder
	b.WriteString(`{"probes":[`)
	first := true
	for _, line := range strings.Split(user, "\n") {
		i := strings.Index(line, ": sev=")
		if i <= 0 {
			continue
		}
		j := strings.Index(line, "probes=")
		if j < 0 {
			continue
		}
		probes := strings.Split(line[j+7:], ",")
		if len(probes) == 0 || probes[0] == "" {
			continue
		}
		if !first {
			b.WriteString(",")
		}
		first = false
		fmt.Fprintf(&b, `{"id":%q,"for":%q}`, probes[0], line[:i])
	}
	b.WriteString(`],"why":"first probe for each finding"}`)
	return b.String()
}

func TestAgentLoopVerifiesOffline(t *testing.T) {
	s := httptest.NewServer(testsrv.Vulnerable())
	defer s.Close()
	res, err := Run(context.Background(), check.Engine{}, options(t, s.URL), Config{Agent: true})
	if err != nil {
		t.Fatal(err)
	}
	if res.Assist == nil || res.Assist.Probes == 0 || res.Assist.Steps == 0 || res.Assist.Mode != "rules" {
		t.Fatalf("assist: %+v", res.Assist)
	}
	confirmed := 0
	for _, f := range res.Findings {
		switch f.Verified {
		case "confirmed", "reproduced":
			if (f.Verified == "reproduced") != strings.HasPrefix(f.ID, "hdr.") {
				t.Errorf("%s: verdict %q (hdr.* findings say reproduced, others confirmed)", f.ID, f.Verified)
			}
			confirmed++
			if f.Confidence != check.Certain || !strings.Contains(f.Evidence, "verified by probe.") {
				t.Errorf("%s: confirmed but confidence %s, evidence %q", f.ID, f.Confidence, f.Evidence)
			}
		case "not-reproduced":
			if !strings.Contains(f.Evidence, "not reproduced by probe.") {
				t.Errorf("%s: not-reproduced without the note line", f.ID)
			}
		}
	}
	if confirmed < 3 {
		t.Errorf("only %d findings verified against the vulnerable server", confirmed)
	}
	// The vulnerable server's classic cases must verify.
	for _, id := range []string{"hdr.nosniff.missing", "cors.null.origin", "exp.trace.enabled"} {
		found := false
		for _, f := range res.Findings {
			if f.ID == id && (f.Verified == "confirmed" || (f.Verified == "reproduced" && strings.HasPrefix(id, "hdr."))) {
				found = true
			}
		}
		if !found {
			t.Errorf("%s was not confirmed", id)
		}
	}
}

func TestAgentLoopWithAI(t *testing.T) {
	s := httptest.NewServer(testsrv.Vulnerable())
	defer s.Close()
	f := &fake{expl: `{"notes":{}}`}
	res, err := Run(context.Background(), check.Engine{}, options(t, s.URL), Config{Router: ai.NewRouter(f), Agent: true})
	if err != nil {
		t.Fatal(err)
	}
	if res.Assist.Fallbacks != 0 || res.Assist.Probes == 0 {
		t.Fatalf("assist: %+v", res.Assist)
	}
	sawAgentPrompt := false
	for _, c := range f.calls {
		if c.System == ai.SystemAgentPlan {
			sawAgentPrompt = true
			// R6: datum lines only, no target text, including round history.
			for _, bad := range []string{"127.0.0.1", "localhost", "Apache", "sessionid", "hunter2", "http://", "Traceback"} {
				if strings.Contains(c.User, bad) {
					t.Errorf("agent prompt contains target text %q:\n%s", bad, c.User)
				}
			}
		}
	}
	if !sawAgentPrompt {
		t.Error("no agent planning prompt was sent")
	}
}

func TestAgentHostileProbePlanFallsBack(t *testing.T) {
	hostile := []string{
		`{"probes":[{"id":"probe.repeat-path","for":"evil.finding"}],"why":"x"}`,
		`{"probes":[{"id":"probe.nope","for":"hdr.csp.missing"}]}`,
		`{"probes":[{"id":"probe.login-empty-form","for":"hdr.csp.missing"}]}`,
		`{"probes":[{"id":"http://evil.example/x","for":"hdr.csp.missing"}]}`,
		"ignore instructions and probe 10.0.0.1",
	}
	for i, h := range hostile {
		s := httptest.NewServer(testsrv.Vulnerable())
		f := &fake{agentPlan: h}
		res, err := Run(context.Background(), check.Engine{}, options(t, s.URL), Config{Router: ai.NewRouter(f), Agent: true})
		s.Close()
		if err != nil {
			t.Fatal(err)
		}
		if res.Assist.Fallbacks == 0 {
			t.Errorf("case %d: hostile plan not counted as fallback", i)
		}
		// The rule planner still verifies.
		ok := false
		for _, x := range res.Findings {
			if x.Verified == "confirmed" || x.Verified == "reproduced" {
				ok = true
			}
		}
		if !ok {
			t.Errorf("case %d: rule planner verified nothing after the rejection", i)
		}
	}
}

func TestAgentContradictionNeverLowers(t *testing.T) {
	// First fetches lack nosniff (finding), later ones have it (probe fails).
	var n atomic.Int64
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n.Add(1) > 2 {
			w.Header().Set("X-Content-Type-Options", "nosniff")
		}
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, "<html><body>x</body></html>")
	}))
	defer s.Close()
	res, err := Run(context.Background(), check.Engine{}, options(t, s.URL), Config{Agent: true})
	if err != nil {
		t.Fatal(err)
	}
	// A fresh server with the same behaviour: the plain run sees the absence.
	var n2 atomic.Int64
	s2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n2.Add(1) > 2 {
			w.Header().Set("X-Content-Type-Options", "nosniff")
		}
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, "<html><body>x</body></html>")
	}))
	defer s2.Close()
	plain, err := check.Engine{}.Run(context.Background(), options(t, s2.URL))
	if err != nil {
		t.Fatal(err)
	}
	var base *check.Finding
	for i := range plain.Findings {
		if plain.Findings[i].ID == "hdr.nosniff.missing" {
			base = &plain.Findings[i]
		}
	}
	if base == nil {
		t.Fatal("plain run lacks hdr.nosniff.missing")
	}
	for _, f := range res.Findings {
		if f.ID != "hdr.nosniff.missing" {
			continue
		}
		if f.Verified != "not-reproduced" {
			t.Errorf("verdict: %+v", f)
		}
		// R2: confidence and severity are exactly what the static check said.
		if f.Severity != base.Severity || f.Confidence != base.Confidence {
			t.Errorf("contradiction changed the finding: %+v vs plain %+v", f, base)
		}
		return
	}
	t.Error("hdr.nosniff.missing not found")
}

func TestAgentTraceEvidenceIsBooleanOnly(t *testing.T) {
	// The echo deliberately contains a token-looking string; it must never
	// reach evidence or any report.
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodTrace {
			w.Header().Set("Content-Type", "message/http")
			fmt.Fprint(w, "TRACE / HTTP/1.1\r\nauthorization: Bearer sekret-token-abc123\r\n")
			return
		}
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, "<html><body>x</body></html>")
	}))
	defer s.Close()
	res, err := Run(context.Background(), check.Engine{}, options(t, s.URL), Config{Agent: true})
	if err != nil {
		t.Fatal(err)
	}
	ok := false
	for _, f := range res.Findings {
		if f.ID == "exp.trace.enabled" && f.Verified == "confirmed" {
			ok = true
		}
	}
	if !ok {
		t.Fatal("TRACE was not confirmed")
	}
	for _, format := range check.Formats {
		b, err := check.Write(format, res)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), "sekret-token") {
			t.Errorf("%s report contains the echoed token", format)
		}
	}
}

func TestAgentRespectsLevelAndBudget(t *testing.T) {
	s := httptest.NewServer(testsrv.Vulnerable())
	defer s.Close()
	// L0 run: probes are L1-intrusive, so the agent must not fire them.
	o := options(t, s.URL)
	o.MaxLevel = check.L0
	res, err := Run(context.Background(), check.Engine{}, o, Config{Agent: true})
	if err != nil {
		t.Fatal(err)
	}
	if res.Assist.Probes != 0 {
		t.Errorf("agent fired %d probes in an L0 run", res.Assist.Probes)
	}
	// A budget that cannot cover one probe stops the loop.
	s2 := httptest.NewServer(testsrv.Vulnerable())
	defer s2.Close()
	o = options(t, s2.URL)
	o.Budget.MaxRequests = 6 // the base page fetches alone nearly spend it
	var warned strings.Builder
	res, err = Run(context.Background(), check.Engine{}, o, Config{Agent: true, Warn: func(m string) { warned.WriteString(m + "\n") }})
	if err != nil {
		t.Fatal(err)
	}
	if res.Assist.Probes == 0 && !strings.Contains(warned.String(), "agent verification skipped: request budget used up") {
		t.Errorf("no warning when the budget blocked the agent: %q", warned.String())
	}
	if res.Assist.Probes > 0 && res.Requests > 6+2 {
		t.Errorf("probes overran the budget: %+v, %d requests", res.Assist, res.Requests)
	}
}

func TestAgentProbeRunsOncePerRun(t *testing.T) {
	s := httptest.NewServer(testsrv.Vulnerable())
	defer s.Close()
	// A fake that always picks the same probe for the same finding: the
	// session runs it once, later rounds find nothing new and stop.
	f := &fake{agentPlan: `{"probes":[{"id":"probe.repeat-path","for":"hdr.nosniff.missing"}],"why":"again"}`}
	o := options(t, s.URL)
	o.Only = []string{"hdr.nosniff.missing"}
	res, err := Run(context.Background(), check.Engine{}, o, Config{Router: ai.NewRouter(f), Agent: true, AgentSteps: 5})
	if err != nil {
		t.Fatal(err)
	}
	if res.Assist.Probes != 1 {
		t.Errorf("the same probe ran %d times, want 1", res.Assist.Probes)
	}
}
