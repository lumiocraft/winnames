package engine

import (
	"fmt"
	"time"

	"github.com/lumiocraft/classload/internal/metrics"
	"github.com/lumiocraft/classload/internal/spec"
)

func pick(snap metrics.Snapshot, t spec.Threshold) metrics.Stats {
	switch {
	case t.Scenario != "" && t.Step != "":
		return snap.ByStep[metrics.Series{Scenario: t.Scenario, Step: t.Step}]
	case t.Scenario != "":
		return snap.ByScenario[t.Scenario]
	}
	return snap.Total
}

func distValue(d metrics.Dist, agg string) (float64, bool) {
	ms := func(ns int64) float64 { return float64(ns) / float64(time.Millisecond) }
	switch agg {
	case "p50":
		return ms(d.P50), true
	case "p90":
		return ms(d.P90), true
	case "p95":
		return ms(d.P95), true
	case "p99":
		return ms(d.P99), true
	case "p999":
		return ms(d.P999), true
	case "avg":
		return ms(d.Mean), true
	case "min":
		return ms(d.Min), true
	case "max":
		return ms(d.Max), true
	}
	return 0, false
}

// EvalThreshold computes the actual value of a threshold from a snapshot.
// Latency metrics use the corrected response latency, in milliseconds.
// http_req_failed and checks report a fraction (0..1) for agg "rate".
func EvalThreshold(snap metrics.Snapshot, t spec.Threshold) ThresholdResult {
	return evalThreshold(snap, t, snap.Taken.Sub(snap.Started).Seconds())
}

// evalThreshold is EvalThreshold with the elapsed seconds given, so a run with
// a warmup can leave the discarded window out of its rates.
func evalThreshold(snap metrics.Snapshot, t spec.Threshold, elapsed float64) ThresholdResult {
	st := pick(snap, t)
	res := ThresholdResult{Threshold: t}
	switch t.Metric {
	case "http_req_duration":
		var ok bool
		if res.Actual, ok = distValue(st.Response, t.Agg); !ok {
			res.Invalid = "unknown aggregate " + t.Agg
		}
		res.Unit = "ms"
	case "http_req_service_duration":
		var ok bool
		if res.Actual, ok = distValue(st.Service, t.Agg); !ok {
			res.Invalid = "unknown aggregate " + t.Agg
		}
		res.Unit = "ms"
	case "http_req_failed":
		if t.Agg == "count" {
			res.Actual = float64(st.Failed)
		} else if st.Count > 0 {
			res.Actual = float64(st.Failed) / float64(st.Count)
		}
	case "http_reqs":
		res.Actual = float64(st.Count)
		if t.Agg == "rate" && elapsed > 0 {
			res.Actual /= elapsed
		}
	case "iterations":
		res.Actual = float64(snap.Iterations)
		if t.Agg == "rate" && elapsed > 0 {
			res.Actual /= elapsed
		}
	case "dropped_iterations", "dropped":
		res.Actual = float64(st.Dropped)
	case "dropped_rate":
		// share of planned arrivals that found no free VU; latency of a run with drops is understated
		if st.Count > 0 {
			res.Actual = float64(st.Dropped) / float64(st.Count)
		} else {
			res.NoData = true
		}
	default:
		res.Invalid = "unknown metric " + t.Metric
	case "checks":
		if n := snap.ChecksPassed + snap.ChecksFailed; n > 0 {
			res.Actual = float64(snap.ChecksPassed) / float64(n)
		} else {
			res.Actual = 1
		}
	}
	switch t.Metric {
	case "http_req_duration", "http_req_service_duration":
		res.NoData = st.Count-st.Failed <= 0
	case "http_req_failed":
		res.NoData = st.Count <= 0
	}
	switch t.Op {
	case "<":
		res.Pass = res.Actual < t.Value
	case "<=":
		res.Pass = res.Actual <= t.Value
	case ">":
		res.Pass = res.Actual > t.Value
	case ">=":
		res.Pass = res.Actual >= t.Value
	case "==":
		res.Pass = res.Actual == t.Value
	case "!=":
		res.Pass = res.Actual != t.Value
	}
	if res.Invalid != "" {
		res.Pass = false // an unknown metric or aggregate never passes silently
	}
	if elapsed < 1 {
		res.Pending = true // the first second of samples is too little to judge
	}
	if res.NoData {
		res.Pass = false // an empty histogram never passes
	}
	return res
}

// HighFailWarning describes a run where many requests failed and no threshold
// judged the failure rate, so a "passed" verdict must not hide it. Empty when
// the failure rate is under 5%, when nothing was sent, or when a threshold on
// http_req_failed exists. The verdict itself is unchanged.
func HighFailWarning(r *Result) string {
	for _, th := range r.Thresholds {
		if th.Threshold.Metric == "http_req_failed" {
			return "" // a threshold already judged the failure rate
		}
	}
	s := r.Snapshot.Total
	sent := s.Count - s.Dropped
	if sent <= 0 {
		return ""
	}
	fr := float64(s.Failed-s.Dropped) / float64(sent)
	if fr < 0.05 {
		return ""
	}
	return fmt.Sprintf("%.1f%% of requests failed and no threshold covers http_req_failed", fr*100)
}
