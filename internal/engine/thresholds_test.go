package engine

import (
	"testing"
	"time"

	"github.com/lumiocraft/classload/internal/metrics"
	"github.com/lumiocraft/classload/internal/spec"
)

func TestDroppedRateNoDataWhenNothingSent(t *testing.T) {
	r := EvalThreshold(metrics.Snapshot{}, spec.Threshold{Metric: "dropped_rate", Agg: "rate", Op: "<", Value: 0.01})
	if !r.NoData || r.Pass {
		t.Fatalf("%+v", r)
	}
}

func TestWindowSubtractsWarmup(t *testing.T) {
	r := &Result{Started: time.Unix(0, 0), Ended: time.Unix(10, 0), Warmup: 4 * time.Second}
	if w := r.Window(); w != 6 {
		t.Fatalf("window %v, want 6", w)
	}
	r.Warmup = 20 * time.Second
	if w := r.Window(); w != 10 {
		t.Fatalf("a warm-up longer than the run falls back to wall time, got %v", w)
	}
}
