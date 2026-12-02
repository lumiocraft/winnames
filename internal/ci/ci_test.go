package ci

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func sum(p95, failRate, rps float64) *Summary {
	return &Summary{Name: "t", Duration: 10, Metrics: map[string]Metric{
		"http_req_duration": {Avg: p95 / 2, P95: p95, Count: 1000},
		"http_req_failed":   {Rate: failRate, Count: 1000},
		"iterations":        {Rate: rps, Count: 1000},
	}}
}

func TestParseThreshold(t *testing.T) {
	good := []string{"p(95)<500", "p(99.9) <= 1200", "avg>0", "rate==0", "max!=3"}
	for _, g := range good {
		if _, err := ParseThreshold("m", g); err != nil {
			t.Errorf("%q: %v", g, err)
		}
	}
	bad := []string{"", "p(95)", "p(95)<abc", "p(50)<3", "<5"}
	for _, b := range bad {
		if _, err := ParseThreshold("m", b); err == nil {
			t.Errorf("%q should fail", b)
		}
	}
}

func TestEvaluate(t *testing.T) {
	ts, _ := ParseSet([]string{"http_req_duration:p(95)<500", "http_req_failed:rate<0.01"})
	if _, ok := Evaluate(sum(400, 0.001, 50), ts); !ok {
		t.Fatal("should pass")
	}
	if r, ok := Evaluate(sum(600, 0.001, 50), ts); ok || r[0].Pass {
		t.Fatal("p95 600 must fail")
	}
	// boundary is strict
	if _, ok := Evaluate(sum(500, 0, 1), ts); ok {
		t.Fatal("p95 == 500 must fail for <")
	}
	// missing metric fails
	ts2, _ := ParseSet([]string{"http_req_duraton:p(95)<500"})
	r, ok := Evaluate(sum(1, 0, 1), ts2)
	if ok || r[0].Error == "" {
		t.Fatal("typo must fail loudly")
	}
}

func TestRegression(t *testing.T) {
	rules, err := ParseRules([]string{"http_req_duration:p(95):+10%", "iterations:rate:-5%"})
	if err != nil {
		t.Fatal(err)
	}
	base := sum(100, 0, 100)
	if _, ok := Compare(base, sum(109, 0, 96), rules); !ok {
		t.Fatal("within limits should pass")
	}
	f, ok := Compare(base, sum(111, 0, 100), rules)
	if ok || !f[0].Regressed {
		t.Fatal("latency +11% must regress")
	}
	f, ok = Compare(base, sum(100, 0, 90), rules)
	if ok || !f[1].Regressed {
		t.Fatal("throughput -10% must regress")
	}
	// getting better never regresses
	if _, ok := Compare(base, sum(50, 0, 200), rules); !ok {
		t.Fatal("improvement must pass")
	}
	if _, err := ParseRules([]string{"x:y:+1%"}); err == nil {
		t.Fatal("bad stat")
	}
}

func TestJUnit(t *testing.T) {
	ts, _ := ParseSet([]string{"http_req_duration:p(95)<500", "http_req_failed:rate<0.01"})
	res, _ := Evaluate(sum(600, 0, 1), ts)
	var b bytes.Buffer
	if err := WriteJUnit(&b, sum(600, 0, 1), res, nil); err != nil {
		t.Fatal(err)
	}
	var s jSuite
	if err := xml.Unmarshal(b.Bytes(), &s); err != nil {
		t.Fatalf("not valid xml: %v\n%s", err, b.String())
	}
	if s.Tests != 2 || s.Failures != 1 {
		t.Fatalf("tests=%d failures=%d", s.Tests, s.Failures)
	}
}

func write(t *testing.T, dir, name string, s *Summary) string {
	p := filepath.Join(dir, name)
	b, _ := json.Marshal(s)
	os.WriteFile(p, b, 0o644)
	return p
}

func TestGateExitCodes(t *testing.T) {
	d := t.TempDir()
	cur := write(t, d, "cur.json", sum(120, 0, 100))
	base := write(t, d, "base.json", sum(100, 0, 100))
	run := func(a ...string) (int, string) {
		var o, e bytes.Buffer
		c := Gate(a, &o, &e)
		return c, o.String() + e.String()
	}
	if c, _ := run("--summary", cur, "--threshold", "http_req_duration:p(95)<500"); c != 0 {
		t.Fatal("pass:", c)
	}
	if c, _ := run("--summary", cur, "--threshold", "http_req_duration:p(95)<100"); c != ExitThreshold {
		t.Fatal("thr:", c)
	}
	j := filepath.Join(d, "r.xml")
	if c, _ := run("--summary", cur, "--baseline", base, "--regression", "http_req_duration:p(95):+10%", "--junit", j); c != ExitRegression {
		t.Fatal("reg:", c)
	}
	if b, _ := os.ReadFile(j); !strings.Contains(string(b), "Regression") {
		t.Fatal("junit lacks regression")
	}
	if c, _ := run("--summary", cur); c != ExitUsage {
		t.Fatal("no rules:", c)
	}
	if c, _ := run("--summary", "/nope.json", "--threshold", "a:avg<1"); c != ExitUsage {
		t.Fatal("missing file:", c)
	}
	if c, _ := run("--summary", cur, "--regression", "a:avg:+1%"); c != ExitUsage {
		t.Fatal("regression w/o baseline:", c)
	}
	_, out := run("--summary", cur, "--threshold", "http_req_duration:p(95)<100", "--github")
	if !strings.Contains(out, "::error") {
		t.Fatal("no annotation:", out)
	}
}

func TestTagScoped(t *testing.T) {
	ts, err := ParseSet([]string{"http_req_duration{scenario:login}:p(95)<300", "x:avg<1"})
	if err != nil {
		t.Fatal(err)
	}
	if ts[0].Metric != "http_req_duration{scenario:login}" || ts[0].Value != 300 {
		t.Fatalf("%+v", ts[0])
	}
}

func TestWebhookAndProm(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = string(b)
	}))
	defer srv.Close()
	if err := Notify(srv.URL, "hello"); err != nil || !strings.Contains(got, "hello") {
		t.Fatal(err, got)
	}
	if Notify("file:///etc/passwd", "x") == nil {
		t.Fatal("non-http must be refused")
	}
	var b bytes.Buffer
	WritePrometheus(&b, sum(100, 0, 5))
	if !strings.Contains(b.String(), `classload_http_req_duration_p95{test="t"} 100`) {
		t.Fatal(b.String())
	}
}
