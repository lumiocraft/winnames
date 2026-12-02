package cluster

import (
	"fmt"
	"time"

	"github.com/lumiocraft/classload/internal/engine"
	"github.com/lumiocraft/classload/internal/metrics"
	"github.com/lumiocraft/classload/internal/spec"
)

// Evaluate judges thresholds on a merged snapshot. Duration metrics use the
// corrected response latency (measured from the intended start), in
// milliseconds. elapsed is the run time so far, for rates.
func Evaluate(ths []spec.Threshold, s metrics.Snapshot, elapsed time.Duration) []engine.ThresholdResult {
	out := make([]engine.ThresholdResult, 0, len(ths))
	for _, th := range ths {
		v, unit, err := measure(th, s, elapsed)
		r := engine.ThresholdResult{Threshold: th, Actual: v, Unit: unit}
		if err != nil {
			r.Unit = "invalid: " + err.Error()
		} else {
			switch th.Op {
			case "<":
				r.Pass = v < th.Value
			case "<=":
				r.Pass = v <= th.Value
			case ">":
				r.Pass = v > th.Value
			case ">=":
				r.Pass = v >= th.Value
			default:
				r.Unit = "invalid: operator " + th.Op
			}
		}
		out = append(out, r)
	}
	return out
}

func pick(th spec.Threshold, s metrics.Snapshot) (metrics.Stats, error) {
	switch {
	case th.Scenario == "" && th.Step == "":
		return s.Total, nil
	case th.Step == "":
		st, ok := s.ByScenario[th.Scenario]
		if !ok {
			return st, fmt.Errorf("no scenario %q", th.Scenario)
		}
		return st, nil
	case th.Scenario != "":
		st, ok := s.ByStep[metrics.Series{Scenario: th.Scenario, Step: th.Step}]
		if !ok {
			return st, fmt.Errorf("no step %q in scenario %q", th.Step, th.Scenario)
		}
		return st, nil
	}
	return metrics.Stats{}, fmt.Errorf("a step threshold needs its scenario")
}

func measure(th spec.Threshold, s metrics.Snapshot, elapsed time.Duration) (float64, string, error) {
	secs := elapsed.Seconds()
	switch th.Metric {
	case "http_req_duration":
		st, err := pick(th, s)
		if err != nil {
			return 0, "", err
		}
		d := st.Response
		var ns int64
		switch th.Agg {
		case "p50":
			ns = d.P50
		case "p90":
			ns = d.P90
		case "p95":
			ns = d.P95
		case "p99":
			ns = d.P99
		case "p999":
			ns = d.P999
		case "avg":
			ns = d.Mean
		case "min":
			ns = d.Min
		case "max":
			ns = d.Max
		default:
			return 0, "", fmt.Errorf("aggregate %q does not apply to durations", th.Agg)
		}
		return float64(ns) / 1e6, "ms", nil
	case "http_req_failed":
		st, err := pick(th, s)
		if err != nil {
			return 0, "", err
		}
		switch th.Agg {
		case "rate":
			if st.Count == 0 {
				return 0, "", nil
			}
			return float64(st.Failed) / float64(st.Count), "", nil
		case "count":
			return float64(st.Failed), "", nil
		}
	case "http_reqs":
		st, err := pick(th, s)
		if err != nil {
			return 0, "", err
		}
		switch th.Agg {
		case "count":
			return float64(st.Count), "", nil
		case "rate":
			if secs > 0 {
				return float64(st.Count) / secs, "/s", nil
			}
			return 0, "/s", nil
		}
	case "iterations":
		switch th.Agg {
		case "count":
			return float64(s.Iterations), "", nil
		case "rate":
			if secs > 0 {
				return float64(s.Iterations) / secs, "/s", nil
			}
			return 0, "/s", nil
		}
	case "checks":
		switch th.Agg {
		case "rate":
			n := s.ChecksPassed + s.ChecksFailed
			if n == 0 {
				return 1, "", nil
			}
			return float64(s.ChecksPassed) / float64(n), "", nil
		case "count":
			return float64(s.ChecksPassed), "", nil
		}
	default:
		return 0, "", fmt.Errorf("unknown metric %q", th.Metric)
	}
	return 0, "", fmt.Errorf("aggregate %q does not apply to %s", th.Agg, th.Metric)
}
