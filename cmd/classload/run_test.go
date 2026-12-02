package main

import (
	"bytes"
	"github.com/lumiocraft/classload/internal/engine"
	"github.com/lumiocraft/classload/internal/metrics"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeTest(t *testing.T, body string) string {
	p := filepath.Join(t.TempDir(), "t.yaml")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestRunNoFileExits2(t *testing.T) {
	var o, e bytes.Buffer
	if c := cmdRun(nil, &o, &e); c != exitUsage {
		t.Fatalf("exit %d", c)
	}
}

func TestDidYouMean(t *testing.T) {
	if didYouMean("rnu") != "run" || didYouMean("zzzzzzzz") != "" {
		t.Fatal("did you mean")
	}
}

func TestRunLocalPasses(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	defer srv.Close()
	f := writeTest(t, "name: t\ntarget: {base_url: \""+srv.URL+"\"}\nscenarios:\n  - name: s\n    workload: {model: closed, vus: 2, duration: 1s}\n    steps: [{name: a, http: {path: /}}]\nthresholds:\n  - {metric: http_req_failed, agg: rate, op: \"<\", value: 0.01}\n")
	var o, e bytes.Buffer
	if c := cmdRun([]string{f, "--quiet"}, &o, &e); c != exitOK || !strings.Contains(o.String(), "RESULT: passed") {
		t.Fatalf("exit %d out %q err %q", c, o.String(), e.String())
	}
}

func TestRunDeadTargetFails(t *testing.T) {
	f := writeTest(t, "name: t\ntarget: {base_url: \"http://127.0.0.1:1\"}\nscenarios:\n  - name: s\n    workload: {model: closed, vus: 1, duration: 1s}\n    steps: [{name: a, http: {path: /}}]\n")
	var o, e bytes.Buffer
	if c := cmdRun([]string{f, "--quiet"}, &o, &e); c != exitFailed || strings.Contains(o.String(), "RESULT: passed") {
		t.Fatalf("exit %d out %q", c, o.String())
	}
}

func TestRunRefusesNonLocal(t *testing.T) {
	f := writeTest(t, "name: t\ntarget: {base_url: \"http://example.com\"}\nscenarios:\n  - name: s\n    workload: {model: closed, vus: 1, duration: 1s}\n    steps: [{name: a, http: {path: /}}]\n")
	var o, e bytes.Buffer
	if c := cmdRun([]string{f, "--quiet"}, &o, &e); c != exitRefused {
		t.Fatalf("exit %d", c)
	}
}

func TestOverCapRefusedNamesFlag(t *testing.T) {
	f := writeTest(t, "name: t\ntarget: {base_url: \"http://127.0.0.1:1\"}\nscenarios:\n  - name: s\n    workload: {model: closed, vus: 5000, duration: 1s}\n    steps: [{name: a, http: {path: /}}]\n")
	var o, e bytes.Buffer
	if c := cmdRun([]string{f, "--quiet"}, &o, &e); c != exitRefused || !strings.Contains(e.String(), "--max-vus") {
		t.Fatalf("exit %d err %q", c, e.String())
	}
}

func TestDefaultVerdictFailsOnMajorityFailures(t *testing.T) {
	r := &engine.Result{}
	r.Snapshot.Total.Count, r.Snapshot.Total.Failed = 84800, 84792
	r.Snapshot.Total.Errors = map[metrics.ErrKind]int64{"network": 84792}
	if !defaultFail(r) || !strings.Contains(resultLine(r), "failed") || !strings.Contains(resultLine(r), "% of requests failed") {
		t.Fatalf("%q", resultLine(r))
	}
	r.Thresholds = []engine.ThresholdResult{{Pass: true}}
	if defaultFail(r) {
		t.Fatal("with thresholds the thresholds decide")
	}
}

func TestDegradedNeverPrintsPass(t *testing.T) {
	r := &engine.Result{}
	r.Snapshot.Total.Count = 100
	var b bytes.Buffer
	printResultD(&b, nil, r, false, 0, true)
	if strings.Contains(b.String(), "RESULT: passed") || !strings.Contains(b.String(), "degraded") {
		t.Fatalf("%q", b.String())
	}
}

func TestRPSCapNote(t *testing.T) {
	r := &engine.Result{Started: time.Unix(0, 0), Ended: time.Unix(10, 0)}
	r.Snapshot.Total.Count = 19000
	if !strings.Contains(rpsCapNote(r, 2000), "rate limited by -max-rps") {
		t.Fatal("expected note at the cap")
	}
	r.Snapshot.Total.Count = 5000
	if rpsCapNote(r, 2000) != "" {
		t.Fatal("no note below the cap")
	}
}

func TestGRPCCodeBreakdownPrinted(t *testing.T) {
	r := &engine.Result{}
	r.Snapshot.Total.Count, r.Snapshot.Total.Failed = 200, 200
	r.Snapshot.Total.Errors = map[metrics.ErrKind]int64{"status": 200}
	r.Snapshot.Total.Status = map[int]int64{5: 200}
	var b bytes.Buffer
	printResultD(&b, nil, r, false, 0, false)
	out := b.String()
	if !strings.Contains(out, "grpc status NotFound(5)=200") {
		t.Fatalf("the gRPC code breakdown is missing: %q", out)
	}

	// plain HTTP statuses never trigger the gRPC line
	r.Snapshot.Total.Status = map[int]int64{200: 180, 500: 20}
	b.Reset()
	printResultD(&b, nil, r, false, 0, false)
	if strings.Contains(b.String(), "grpc status") {
		t.Fatalf("HTTP statuses must not print a gRPC line: %q", b.String())
	}
}
