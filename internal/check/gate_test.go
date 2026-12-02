package check

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/lumiocraft/classload/internal/check/testsrv"
	"github.com/lumiocraft/classload/internal/safety"
	"github.com/lumiocraft/classload/internal/spec"
)

type recorder struct {
	mu      sync.Mutex
	n       int
	methods map[string]int
	posts   map[string]bool
	h       http.Handler
}

func (r *recorder) ServeHTTP(w http.ResponseWriter, q *http.Request) {
	r.mu.Lock()
	r.n++
	if r.methods == nil {
		r.methods, r.posts = map[string]int{}, map[string]bool{}
	}
	r.methods[q.Method]++
	if q.Method == "POST" {
		r.posts[q.URL.Path] = true
	}
	r.mu.Unlock()
	r.h.ServeHTTP(w, q)
}

func TestBlocklistRefusedTwice(t *testing.T) {
	for _, host := range []string{"duoforge.online", "DUOFORGE.ONLINE.", "www.duoforge.online"} {
		test := &spec.Test{Target: spec.Target{BaseURL: "https://" + host}}
		so := safety.Options{}
		d := safety.Check(test, so)
		if d.Err() == nil {
			t.Fatalf("%s: safety.Check allowed it", host)
		}
		if _, err := (Engine{}).Run(context.Background(), Options{Test: test, Decision: d, Safety: so, MaxLevel: L1}); !errors.Is(err, ErrRefused) {
			t.Fatalf("%s: Run = %v", host, err)
		}
		// Second layer: even a forged clean Decision does not get past the request gate.
		forged := safety.Decision{Host: host}
		if _, err := (Engine{}).Run(context.Background(), Options{Test: test, Decision: forged, Safety: so, MaxLevel: L1}); !errors.Is(err, ErrRefused) {
			t.Fatalf("%s forged: Run = %v", host, err)
		}
	}
}

func TestNonLocalNeedsConfirmation(t *testing.T) {
	test := &spec.Test{Target: spec.Target{BaseURL: "https://example.test"}}
	d := safety.Check(test, safety.Options{})
	if d.Err() == nil {
		t.Fatal("non-local target allowed without ownership, --yes and allowlist")
	}
	if _, err := (Engine{}).Plan(Options{Test: test, Decision: d, MaxLevel: L1}); !errors.Is(err, ErrRefused) {
		t.Fatal(err)
	}
}

func TestPlanSendsNothing(t *testing.T) {
	rec := &recorder{h: testsrv.Vulnerable()}
	s := httptest.NewServer(rec)
	defer s.Close()
	p, err := Engine{}.Plan(opts(t, s.URL, fullInputs()))
	if err != nil || len(p.Checks) < 25 || p.MaxRequests == 0 {
		t.Fatalf("%v %+v", err, p)
	}
	if rec.n != 0 {
		t.Fatalf("Plan sent %d requests", rec.n)
	}
}

func TestLevelL2NeedsConfirmation(t *testing.T) {
	s := httptest.NewServer(testsrv.Clean())
	defer s.Close()
	o := opts(t, s.URL, Inputs{})
	o.MaxLevel = L2
	// Without the typed confirmation L2 is refused before anything is sent.
	if _, err := (Engine{}).Run(context.Background(), o); !errors.Is(err, ErrRefused) {
		t.Fatal(err)
	}
}

func TestBudgetEnforcedInOnePlace(t *testing.T) {
	rec := &recorder{h: testsrv.Vulnerable()}
	s := httptest.NewServer(rec)
	defer s.Close()
	o := opts(t, s.URL, fullInputs())
	o.Budget.MaxRequests = 10
	res := runCheck(t, o)
	if res.Requests > 10 || rec.n > 10 {
		t.Fatalf("budget 10, sent %d, server saw %d", res.Requests, rec.n)
	}
	budgetSkips := 0
	for _, k := range res.Skipped {
		if k.Reason == "budget used up" {
			budgetSkips++
		}
	}
	if budgetSkips == 0 {
		t.Fatalf("no check reported the budget: %v", res.Skipped)
	}
	// Byte budget: the body-size check must not send 10 MiB when only 1 MiB is allowed.
	rec2 := &recorder{h: testsrv.Vulnerable()}
	s2 := httptest.NewServer(rec2)
	defer s2.Close()
	o = opts(t, s2.URL, fullInputs())
	o.Only = []string{"res.bodylimit"}
	o.Budget.MaxBytesSent = 1 << 20
	res = runCheck(t, o)
	if res.BytesSent > 1<<20 {
		t.Fatalf("sent %d bytes with a 1 MiB budget", res.BytesSent)
	}
}

func TestOnlyReadMostlyMethods(t *testing.T) {
	rec := &recorder{h: testsrv.Vulnerable()}
	s := httptest.NewServer(rec)
	defer s.Close()
	res := runCheck(t, opts(t, s.URL, fullInputs()))
	for m := range rec.methods {
		switch m {
		case "GET", "OPTIONS", "TRACE", "POST":
		default:
			t.Errorf("method %s was sent", m)
		}
	}
	for p := range rec.posts {
		if p != "/api" && p != "/login" {
			t.Errorf("POST to %s, which the owner did not name", p)
		}
	}
	if rec.n != res.Requests {
		t.Errorf("server saw %d requests, report says %d", rec.n, res.Requests)
	}
}

func TestSendRefusesMutationsAndUnnamedPOST(t *testing.T) {
	s := httptest.NewServer(testsrv.Clean())
	defer s.Close()
	o, u, _ := Engine{}.normalise(opts(t, s.URL, Inputs{APIPath: "/api"}))
	r := newRun(o, u)
	for _, m := range []string{"PUT", "DELETE", "PATCH", "CONNECT"} {
		if _, err := r.send(context.Background(), req{Method: m, URL: s.URL + "/"}); !errors.Is(err, ErrRefused) {
			t.Errorf("%s: %v", m, err)
		}
	}
	if _, err := r.send(context.Background(), req{Method: "POST", URL: s.URL + "/other", Body: []byte("x")}); !errors.Is(err, ErrRefused) {
		t.Errorf("POST to unnamed path: %v", err)
	}
	if _, err := r.send(context.Background(), req{Method: "GET", URL: "https://duoforge.online/"}); !errors.Is(err, ErrRefused) {
		t.Errorf("blocked host: %v", err)
	}
	if _, err := r.send(context.Background(), req{Method: "GET", URL: "http://some-other-host.example/"}); !errors.Is(err, ErrRefused) {
		t.Errorf("unlisted host: %v", err)
	}
	if n, _ := r.counts(); n != 0 {
		t.Errorf("refused requests were counted as sent: %d", n)
	}
}

func TestRedirectsAreNotFollowed(t *testing.T) {
	var other int
	away := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { other++ }))
	defer away.Close()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, away.URL+"/x", http.StatusFound)
	}))
	defer s.Close()
	res := runCheck(t, opts(t, s.URL, Inputs{}))
	if other != 0 {
		t.Fatalf("the client followed a redirect to another host (%d hits)", other)
	}
	if res.Requests == 0 {
		t.Fatal("nothing sent")
	}
}

func TestEvidenceRedactionAndLimit(t *testing.T) {
	d, _ := ByID("hdr.banner.version")
	f := find(d, Certain, "http://x.test/?token=abcdef123456&q=1", "Authorization: Bearer abcdefghijklmnopqrstuv "+strings.Repeat("z", 900))
	if strings.Contains(f.Evidence, "abcdefghijklmnopqrstuv") || strings.Contains(f.URL, "abcdef123456") {
		t.Fatalf("secret in finding: %+v", f)
	}
	if len(f.Evidence) > 520 {
		t.Fatalf("evidence not truncated: %d", len(f.Evidence))
	}
}

func TestCatalogAndImplementationsMatch(t *testing.T) {
	for _, d := range Catalog {
		_, ok := impls[d.ID]
		switch {
		case d.Level <= L1 && !ok:
			t.Errorf("%s: no implementation", d.ID)
		case d.Level == L2 && !ok && d.ID != "res.overload.degrade":
			// Only the overload ramp is still out of this build.
			t.Errorf("%s: L2 check has no implementation", d.ID)
		}
	}
	for id := range impls {
		if _, ok := ByID(id); !ok {
			t.Errorf("implementation %s has no catalogue entry", id)
		}
	}
}

func sample(t *testing.T) *Result {
	s := httptest.NewServer(testsrv.Vulnerable())
	defer s.Close()
	res := runCheck(t, opts(t, s.URL, fullInputs()))
	res.Findings[0].Evidence = `<script>alert(1)</script> "q"`
	return res
}

func TestReports(t *testing.T) {
	res := sample(t)
	for _, f := range Formats {
		b, err := Write(f, res)
		if err != nil || len(b) < 100 {
			t.Fatalf("%s: %v", f, err)
		}
	}
	b, _ := WriteJSON(res)
	var back Result
	if err := json.Unmarshal(b, &back); err != nil || len(back.Findings) != len(res.Findings) {
		t.Fatalf("json: %v", err)
	}
	b, _ = WriteJUnit(res)
	var su juSuite
	if err := xml.Unmarshal(b, &su); err != nil || su.Failures != len(res.Findings) || su.Tests != len(res.Findings)+len(res.Passed)+len(res.Skipped) {
		t.Fatalf("junit: %v failures=%d tests=%d", err, su.Failures, su.Tests)
	}
	b, _ = WriteSARIF(res)
	var sar struct {
		Version string
		Runs    []struct {
			Tool struct {
				Driver struct{ Rules []struct{ ID string } }
			}
			Results []struct{ RuleID string }
		}
	}
	if err := json.Unmarshal(b, &sar); err != nil || sar.Version != "2.1.0" || len(sar.Runs[0].Results) != len(res.Findings) || len(sar.Runs[0].Tool.Driver.Rules) != len(Catalog) {
		t.Fatalf("sarif: %v %+v", err, sar.Version)
	}
	b, _ = WriteHTML(res)
	h := string(b)
	if strings.Contains(h, "<script>alert") || !strings.Contains(h, "&lt;script&gt;") {
		t.Fatal("html did not escape evidence")
	}
	for _, bad := range []string{"gradient", "src=\"http", "<script", "@import", "url("} {
		if strings.Contains(h, bad) {
			t.Errorf("html contains %q", bad)
		}
	}
	if _, err := Write("pdf", res); err == nil {
		t.Fatal("unknown format accepted")
	}
}

func TestHostIsResolvedOnceAndPinned(t *testing.T) {
	s := httptest.NewServer(testsrv.Clean())
	defer s.Close()
	port := s.Listener.Addr().String()[strings.LastIndex(s.Listener.Addr().String(), ":")+1:]
	o, u, err := Engine{}.normalise(opts(t, "http://localhost:"+port, Inputs{}))
	if err != nil {
		t.Fatal(err)
	}
	o.Budget.MaxRequests = 10
	r := newRun(o, u)
	for i := 0; i < 2; i++ {
		if x, err := r.send(context.Background(), req{Method: "GET", URL: "http://localhost:" + port + "/"}); err != nil || x.Err != nil {
			t.Fatalf("%v %v", err, x)
		}
	}
	if ip := r.pins["localhost"]; ip == "" {
		t.Fatal("host not pinned")
	}
	r.pins["localhost"] = "203.0.113.9" // a different, non-loopback address: DialControlFor must refuse it
	if x, _ := r.send(context.Background(), req{Method: "GET", URL: "http://localhost:" + port + "/"}); x == nil || x.Err == nil {
		t.Fatal("dial to a non-loopback address was allowed for a local run")
	}
}
