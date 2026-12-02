package engine

import (
	"testing"
	"time"

	"github.com/lumiocraft/classload/internal/metrics"
	"github.com/lumiocraft/classload/internal/spec"
)

// A run that needs 0.3s of graceful-stop tail after its 5s of load divides
// rates by the 5s the samples cover, not the 5.3s wall time.
func TestWindowEndsAtLastSample(t *testing.T) {
	r := &Result{Started: time.Unix(0, 0), Ended: time.Unix(5, 300000000)}
	r.Snapshot.LastEnd = time.Unix(5, 0)
	if w := r.Window(); w != 5 {
		t.Fatalf("window %v, want 5", w)
	}
}

func TestWindowIgnoresFutureLastEnd(t *testing.T) {
	r := &Result{Started: time.Unix(0, 0), Ended: time.Unix(5, 0)}
	r.Snapshot.LastEnd = time.Unix(7, 0) // cannot happen; the window never grows past Ended
	if w := r.Window(); w != 5 {
		t.Fatalf("window %v, want 5", w)
	}
}

// Inside the first second of samples a threshold is pending, not pass/fail.
func TestThresholdPendingFirstSecond(t *testing.T) {
	snap := metrics.Snapshot{Started: time.Unix(0, 0), Taken: time.Unix(0, 500000000),
		Total: metrics.Stats{Count: 5}}
	r := EvalThreshold(snap, spec.Threshold{Metric: "http_reqs", Agg: "rate", Op: ">", Value: 1})
	if !r.Pending {
		t.Fatalf("0.5s in: %+v, want pending", r)
	}
	snap.Taken = time.Unix(2, 0)
	r = EvalThreshold(snap, spec.Threshold{Metric: "http_reqs", Agg: "rate", Op: ">", Value: 1})
	if r.Pending {
		t.Fatalf("2s in: %+v, want judged", r)
	}
	if !r.Pass {
		t.Fatalf("2s in: 5 req over 2s is 2.5/s > 1, %+v", r)
	}
}
