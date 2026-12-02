package main

import (
	"strings"
	"testing"

	"github.com/lumiocraft/classload/internal/engine"
	"github.com/lumiocraft/classload/internal/metrics"
	"github.com/lumiocraft/classload/internal/spec"
)

// A dead target must be named, not only counted as "dial=18".
func TestPrintResultNamesTheCauseOfDialErrors(t *testing.T) {
	r := &engine.Result{State: engine.StateDone}
	r.Snapshot.Total = metrics.Stats{Count: 18, Failed: 18, Errors: map[metrics.ErrKind]int64{metrics.ErrDial: 18}, Status: map[int]int64{}}
	r.ErrCauses = map[string]string{"dial": "connection refused to 127.0.0.1:1", "timeout": "timeout"}
	var b strings.Builder
	printResult(&b, &spec.Test{}, r, false, 0)
	out := b.String()
	if !strings.Contains(out, "cause     dial: connection refused to 127.0.0.1:1") {
		t.Fatalf("missing cause line\n%s", out)
	}
	if strings.Contains(out, "cause     timeout") {
		t.Fatalf("a kind with no errors must not get a cause line\n%s", out)
	}
}

func TestInterruptedRunPrintsNotAPass(t *testing.T) {
	r := &engine.Result{State: engine.StateDone, AbortedBy: "stopped by user"}
	r.Snapshot.Total = metrics.Stats{Count: 100, Errors: map[metrics.ErrKind]int64{}, Status: map[int]int64{}}
	if got := resultLine(r); !strings.Contains(got, "interrupted") || strings.Contains(got, "passed") {
		t.Fatalf("quiet line: %q", got)
	}
	var b strings.Builder
	printResult(&b, &spec.Test{}, r, false, 0)
	if out := b.String(); !strings.Contains(out, "RESULT: interrupted") || strings.Contains(out, "RESULT: passed") {
		t.Fatalf("full output:\n%s", out)
	}
}

func TestNoRequestsSentIsAWarning(t *testing.T) {
	r := &engine.Result{}
	if !noRequestsSent(r) || !hasWarnings(r) {
		t.Fatal("a finished run with zero requests must warn")
	}
}
