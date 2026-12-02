package engine

import "testing"

func TestInterruptedRunIsNeverAPass(t *testing.T) {
	r := Result{State: StateDone, AbortedBy: "stopped by user"}
	if !r.Interrupted() {
		t.Fatal("a run stopped by the user must report Interrupted")
	}
	if r.Passed() {
		t.Fatal("an interrupted run must not pass")
	}
	if (Result{State: StateDone}).Interrupted() {
		t.Fatal("a finished run is not interrupted")
	}
	if !(Result{State: StateDone}).Passed() {
		t.Fatal("a finished run with no failing threshold passes")
	}
	// a threshold abort keeps its own verdict and is not "interrupted"
	if (Result{State: StateAborted, AbortedBy: "p95 > 500"}).Interrupted() {
		t.Fatal("a threshold abort is not an interruption")
	}
}
