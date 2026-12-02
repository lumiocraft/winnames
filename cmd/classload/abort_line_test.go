package main

import (
	"strings"
	"testing"
	"time"

	"github.com/lumiocraft/classload/internal/engine"
	"github.com/lumiocraft/classload/internal/metrics"
	"github.com/lumiocraft/classload/internal/spec"
)

// A run aborted by an abort_on_fail threshold says what tripped and when,
// even when every request failed (that used to hide the abort).
func TestAbortLineNamesThresholdAndTime(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	r := &engine.Result{State: engine.StateAborted, AbortedBy: "http_req_failed rate < 0.1 (actual 1)", Started: t0, Ended: t0.Add(1300 * time.Millisecond)}
	r.Snapshot.Total = metrics.Stats{Count: 45, Failed: 45, Errors: map[metrics.ErrKind]int64{}, Status: map[int]int64{}}
	want := "ABORTED: http_req_failed rate < 0.1 (actual 1) after 1.3s"
	if got := resultLine(r); got != want {
		t.Fatalf("resultLine = %q, want %q", got, want)
	}
	var b strings.Builder
	printResult(&b, &spec.Test{}, r, false, 0)
	if !strings.Contains(b.String(), want) || strings.Contains(b.String(), "every request failed") {
		t.Fatalf("printResult output:\n%s", b.String())
	}
}
