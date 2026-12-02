package main

import (
	"strings"
	"testing"

	"github.com/lumiocraft/classload/internal/engine"
	"github.com/lumiocraft/classload/internal/spec"
)

// A run in which the safety rules refused requests must never print
// "RESULT: passed", even when no request was sent and no threshold failed.
func TestRefusedRunPrintsRefusedNotPassed(t *testing.T) {
	r := &engine.Result{State: engine.StateDone}
	var b strings.Builder
	printResult(&b, &spec.Test{}, r, false, 1)
	out := b.String()
	if !strings.Contains(out, "REFUSED: 1 request(s)") {
		t.Fatalf("missing REFUSED verdict:\n%s", out)
	}
	if strings.Contains(out, "RESULT: passed") {
		t.Fatalf("a refused run printed passed:\n%s", out)
	}
}
