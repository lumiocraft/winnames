package ci

// -summary-json carries group (transaction) rollups, declared custom metrics,
// and the high-failure-rate warning.

import (
	"strings"
	"testing"
	"time"

	"github.com/lumiocraft/classload/internal/engine"
	"github.com/lumiocraft/classload/internal/metrics"
	"github.com/lumiocraft/classload/internal/spec"
)

func groupedResult() *engine.Result {
	st := metrics.NewStore()
	t0 := time.Now()
	for i := 0; i < 10; i++ {
		start := t0.Add(time.Duration(i) * 100 * time.Millisecond)
		st.Record(metrics.Sample{Scenario: "login", Step: "submit", Protocol: "http", Intended: start, Start: start, End: start.Add(20 * time.Millisecond), Status: 200})
	}
	r := &engine.Result{State: engine.StateDone, Started: t0, Ended: t0.Add(time.Second), Snapshot: st.Snapshot()}
	r.Groups = []engine.GroupStats{{
		Scenario: "login", Group: "checkout", Count: 10, Failed: 2,
		Duration: metrics.Dist{Min: 10e6, Max: 90e6, Mean: 40e6, P50: 35e6, P90: 80e6, P95: 85e6, P99: 89e6, P999: 90e6},
	}}
	r.Custom = []engine.CustomStats{
		{Name: "queue_depth", Kind: "trend", Count: 5, Min: 1, Max: 9, Mean: 4, P50: 3, P90: 8, P95: 9, P99: 9, P999: 9},
		{Name: "cache_hit", Kind: "rate", Count: 10, Rate: 0.8},
		{Name: "bytes_sent", Kind: "counter", Count: 4, Sum: 1000},
	}
	return r
}

func TestFromResultGroupsAndCustom(t *testing.T) {
	s := FromResult("t", groupedResult())
	gd, ok := s.Metrics["group_duration{scenario:login,step:checkout}"]
	if !ok {
		t.Fatalf("missing group_duration in %v", s.Keys())
	}
	if gd.Count != 8 || gd.P95 != 85 {
		t.Errorf("group_duration %+v: 8 finished groups, p95 85ms", gd)
	}
	gf, ok := s.Metrics["group_failed{scenario:login,step:checkout}"]
	if !ok || gf.Count != 10 || gf.Rate != 0.2 {
		t.Errorf("group_failed %+v", gf)
	}
	if q := s.Metrics["queue_depth"]; q.Count != 5 || q.P95 != 9 || q.Med != 3 {
		t.Errorf("trend queue_depth %+v", q)
	}
	if c := s.Metrics["cache_hit"]; c.Rate != 0.8 || c.Count != 10 {
		t.Errorf("rate cache_hit %+v", c)
	}
	if b := s.Metrics["bytes_sent"]; b.Count != 1000 {
		t.Errorf("counter bytes_sent %+v: the total is the count", b)
	}
	// A group threshold re-checked against the stored run sees the group keys.
	ts, err := FromSpec([]spec.Threshold{
		{Metric: "group_duration", Scenario: "login", Step: "checkout", Agg: "p95", Op: "<", Value: 100},
		{Metric: "group_failed", Scenario: "login", Step: "checkout", Agg: "rate", Op: "<", Value: 0.5},
	})
	if err != nil {
		t.Fatal(err)
	}
	res, ok := Evaluate(s, ts)
	if !ok || !res[0].Pass || !res[1].Pass {
		t.Fatalf("gate against group metrics: %+v", res)
	}
}

func TestFromResultHighFailWarning(t *testing.T) {
	r := groupedResult()
	// No threshold on http_req_failed and a 20% failure rate: the summary
	// must carry the warning even though no threshold fails the run.
	snap := r.Snapshot
	snap.Total = metrics.Stats{Count: 100, Failed: 20}
	r.Snapshot = snap
	s := FromResult("t", r)
	if len(s.Warnings) != 1 || !strings.Contains(s.Warnings[0], "20.0%") {
		t.Fatalf("warnings %v", s.Warnings)
	}
	// A threshold on http_req_failed judged it: no warning.
	r.Thresholds = []engine.ThresholdResult{{Threshold: spec.Threshold{Metric: "http_req_failed", Agg: "rate", Op: "<", Value: 0.5}}}
	s = FromResult("t", r)
	if len(s.Warnings) != 0 {
		t.Fatalf("warnings %v, want none", s.Warnings)
	}
}
