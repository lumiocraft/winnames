package ci

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"

	"github.com/lumiocraft/classload/internal/engine"
	"github.com/lumiocraft/classload/internal/metrics"
	"github.com/lumiocraft/classload/internal/spec"
)

// ScopeKey names a scoped metric: http_req_duration{scenario:login} or
// http_req_duration{scenario:login,step:submit}.
func ScopeKey(metric, scenario, step string) string {
	switch {
	case scenario == "" && step == "":
		return metric
	case step == "":
		return fmt.Sprintf("%s{scenario:%s}", metric, scenario)
	case scenario == "":
		return fmt.Sprintf("%s{step:%s}", metric, step)
	}
	return fmt.Sprintf("%s{scenario:%s,step:%s}", metric, scenario, step)
}

func ms(ns int64) float64 { return float64(ns) / 1e6 }

func perSec(n, secs float64) float64 {
	if secs <= 0 {
		return 0
	}
	return n / secs
}

// distMetric renders a latency distribution (nanoseconds) as a Metric (ms).
func distMetric(d metrics.Dist, cnt int64, secs float64) Metric {
	return Metric{Count: float64(cnt), Rate: perSec(float64(cnt), secs), Min: ms(d.Min), Max: ms(d.Max), Avg: ms(d.Mean),
		Med: ms(d.P50), P90: ms(d.P90), P95: ms(d.P95), P99: ms(d.P99), P999: ms(d.P999)}
}

// customMetric renders one declared custom metric: a counter reports its
// total, a rate its share of true values, a gauge its last value, a trend
// its distribution.
func customMetric(c engine.CustomStats, secs float64) Metric {
	m := Metric{Count: float64(c.Count), Rate: perSec(float64(c.Count), secs)}
	switch c.Kind {
	case "counter":
		m.Count = c.Sum
		m.Rate = perSec(c.Sum, secs)
		m.Avg = c.Mean
	case "rate":
		m.Rate = c.Rate
	case "gauge":
		m.Avg = c.Mean
		m.Min = c.Min
		m.Max = c.Max
		m.Med = c.Last
	default: // trend
		m.Avg = c.Mean
		m.Min = c.Min
		m.Max = c.Max
		m.Med = c.P50
		m.P90 = c.P90
		m.P95 = c.P95
		m.P99 = c.P99
		m.P999 = c.P999
	}
	return m
}

func addStats(m map[string]Metric, scenario, step string, st metrics.Stats, secs float64) {
	per := func(n int64) float64 { return perSec(float64(n), secs) }
	dist := func(d metrics.Dist, cnt int64) Metric { return distMetric(d, cnt, secs) }
	answered := st.Count - st.Dropped
	// Response latency is corrected for coordinated omission (measured from the
	// intended start). Service latency is the uncorrected view, kept beside it.
	m[ScopeKey("http_req_duration", scenario, step)] = dist(st.Response, answered)
	m[ScopeKey("http_req_service_duration", scenario, step)] = dist(st.Service, answered)
	m[ScopeKey("http_reqs", scenario, step)] = Metric{Count: float64(st.Count), Rate: per(st.Count)}
	fr := 0.0
	if st.Count > 0 {
		fr = float64(st.Failed) / float64(st.Count)
	}
	m[ScopeKey("http_req_failed", scenario, step)] = Metric{Count: float64(st.Count), Rate: fr}
	if st.Dropped > 0 {
		m[ScopeKey("dropped_iterations", scenario, step)] = Metric{Count: float64(st.Dropped), Rate: per(st.Dropped)}
	}
}

// FromResult builds the summary JSON of a finished run: overall metrics,
// plus one scoped copy per scenario and per scenario step.
func FromResult(name string, r *engine.Result) *Summary {
	snap := r.Snapshot
	secs := r.Window()
	if secs <= 0 {
		secs = snap.Taken.Sub(snap.Started).Seconds()
	}
	s := &Summary{Name: name, Duration: secs, Metrics: map[string]Metric{}}
	if !r.Started.IsZero() {
		s.Started = r.Started.UTC().Format("2006-01-02T15:04:05Z")
	}
	addStats(s.Metrics, "", "", snap.Total, secs)
	for sc, st := range snap.ByScenario {
		addStats(s.Metrics, sc, "", st, secs)
	}
	for k, st := range snap.ByStep {
		addStats(s.Metrics, k.Scenario, k.Step, st, secs)
	}
	it := float64(snap.Iterations)
	rate := 0.0
	if secs > 0 {
		rate = it / secs
	}
	s.Metrics["iterations"] = Metric{Count: it, Rate: rate}
	if n := snap.ChecksPassed + snap.ChecksFailed; n > 0 {
		s.Metrics["checks"] = Metric{Count: float64(n), Rate: float64(snap.ChecksPassed) / float64(n)}
	}
	// Groups (transactions) roll up as group_duration / group_failed, keyed
	// the way group thresholds name them: the group goes in the step slot.
	for _, g := range r.Groups {
		ok := g.Count - g.Failed
		s.Metrics[ScopeKey("group_duration", g.Scenario, g.Group)] = distMetric(g.Duration, ok, secs)
		fr := 0.0
		if g.Count > 0 {
			fr = float64(g.Failed) / float64(g.Count)
		}
		s.Metrics[ScopeKey("group_failed", g.Scenario, g.Group)] = Metric{Count: float64(g.Count), Rate: fr}
	}
	// Declared custom metrics keep their names, unscoped.
	for _, c := range r.Custom {
		s.Metrics[c.Name] = customMetric(c, secs)
	}
	if r.Interrupted() {
		s.Interrupted = true
		s.Warnings = append(s.Warnings, "the run was stopped before its planned end: these numbers cover only part of the workload")
	}
	if t := r.Snapshot.Total; t.Count-t.Dropped == 0 && !r.Interrupted() && r.State != engine.StateAborted {
		s.Warnings = append(s.Warnings, "no requests were sent: nothing was measured")
	}
	if w := engine.HighFailWarning(r); w != "" {
		s.Warnings = append(s.Warnings, w)
	}
	if r.Knee != nil {
		s.Knee = &Knee{Rate: r.Knee.Rate, VUs: r.Knee.VUs, At: r.Knee.At.Seconds(), Threshold: r.Knee.Threshold}
	}
	return s
}

// WriteSummary writes a Summary as indented JSON.
func WriteSummary(path string, s *Summary) error {
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}

var aggStat = map[string]string{
	"p50": "med", "p90": "p(90)", "p95": "p(95)", "p99": "p(99)", "p999": "p(99.9)",
	"avg": "avg", "min": "min", "max": "max", "rate": "rate", "count": "count",
}

// FromSpec converts the thresholds of a test file into gate rules, so the
// same rules can be re-checked later against a stored run.
func FromSpec(ts []spec.Threshold) ([]Threshold, error) {
	var out []Threshold
	for _, t := range ts {
		stat, ok := aggStat[t.Agg]
		if !ok {
			return nil, fmt.Errorf("threshold on %s: unknown aggregate %q", t.Metric, t.Agg)
		}
		switch t.Op {
		case "<", "<=", ">", ">=", "==", "!=":
		default:
			return nil, fmt.Errorf("threshold on %s: unknown operator %q", t.Metric, t.Op)
		}
		key := ScopeKey(t.Metric, t.Scenario, t.Step)
		out = append(out, Threshold{Metric: key, Expr: stat + t.Op + trim(t.Value), Stat: stat, Op: t.Op, Value: t.Value})
	}
	return out, nil
}

// Metrics lists the metric keys of a summary (for error messages and docs).
func (s *Summary) Keys() []string {
	k := s.names()
	sort.Strings(k)
	return k
}
