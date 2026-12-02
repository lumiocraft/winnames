package main

import (
	"strings"
	"testing"

	"github.com/lumiocraft/classload/internal/engine"
	"github.com/lumiocraft/classload/internal/metrics"
	"github.com/lumiocraft/classload/internal/spec"
)

// 20% of requests failed, no threshold judged it, the run still "passes":
// the console output must carry a visible WARNING line.
func TestPrintResultHighFailWarning(t *testing.T) {
	r := &engine.Result{State: engine.StateDone}
	r.Snapshot.Total = metrics.Stats{Count: 100, Failed: 20, Errors: map[metrics.ErrKind]int64{}, Status: map[int]int64{}}
	var b strings.Builder
	printResult(&b, &spec.Test{}, r, false, 0)
	out := b.String()
	if !strings.Contains(out, "RESULT: passed") {
		t.Fatalf("verdict changed?\n%s", out)
	}
	if !strings.Contains(out, "WARNING  20.0% of requests failed and no threshold covers http_req_failed") {
		t.Fatalf("missing WARNING line\n%s", out)
	}
}

// Under 5% the console stays quiet.
func TestPrintResultNoWarningUnder5Pct(t *testing.T) {
	r := &engine.Result{State: engine.StateDone}
	r.Snapshot.Total = metrics.Stats{Count: 100, Failed: 4, Errors: map[metrics.ErrKind]int64{}, Status: map[int]int64{}}
	var b strings.Builder
	printResult(&b, &spec.Test{}, r, false, 0)
	if strings.Contains(b.String(), "WARNING") {
		t.Fatalf("4%% failed:\n%s", b.String())
	}
}
