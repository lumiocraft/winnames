package engine

import (
	"testing"

	"github.com/lumiocraft/classload/internal/metrics"
	"github.com/lumiocraft/classload/internal/spec"
)

func TestHighFailWarning(t *testing.T) {
	mk := func(sent, failed int64, ths ...spec.Threshold) *Result {
		r := &Result{}
		r.Snapshot.Total = metrics.Stats{Count: sent, Failed: failed}
		for _, th := range ths {
			r.Thresholds = append(r.Thresholds, ThresholdResult{Threshold: th})
		}
		return r
	}
	if w := HighFailWarning(mk(100, 10)); w == "" {
		t.Fatal("10% failed, no threshold: want a warning")
	}
	if w := HighFailWarning(mk(100, 4)); w != "" {
		t.Fatalf("4%% failed: %q, want none under 5%%", w)
	}
	if w := HighFailWarning(mk(100, 10, spec.Threshold{Metric: "http_req_failed", Agg: "rate", Op: "<", Value: 0.5})); w != "" {
		t.Fatalf("threshold judged it: %q, want none", w)
	}
	if w := HighFailWarning(mk(100, 10, spec.Threshold{Metric: "http_req_duration", Agg: "p95", Op: "<", Value: 500})); w == "" {
		t.Fatal("a latency threshold does not judge the failure rate: want a warning")
	}
	if w := HighFailWarning(mk(0, 0)); w != "" {
		t.Fatalf("nothing sent: %q, want none", w)
	}
}
