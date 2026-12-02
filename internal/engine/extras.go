package engine

import (
	"fmt"
	"math"
	"sort"
	"sync"
	"time"

	"github.com/HdrHistogram/hdrhistogram-go"

	"github.com/lumiocraft/classload/internal/metrics"
	"github.com/lumiocraft/classload/internal/spec"
)

// GroupStats is the result of one group (a transaction: the consecutive steps
// that share a group name). Duration is the sum of the step response times in
// the group, think time excluded, over groups that finished without a failure.
type GroupStats struct {
	Scenario string
	Group    string
	Count    int64 // iterations that reached the group
	Failed   int64 // iterations where a step in the group failed
	Duration metrics.Dist
}

// CustomStats is the result of one declared metric. Trend values are in the
// unit of the recorded value (milliseconds for duration, bytes for size).
type CustomStats struct {
	Name  string
	Kind  string
	Count int64 // number of recorded values
	Sum   float64
	Min   float64
	Max   float64
	Mean  float64
	Last  float64
	// Rate is the share of true values (rate kind), 0..1.
	Rate float64
	// P50..P999 are filled for trend metrics.
	P50, P90, P95, P99, P999 float64
}

type gkey struct{ scenario, group string }

type groupAgg struct {
	count, failed int64
	h             *hdrhistogram.Histogram
}

type customAgg struct {
	kind                string
	count, trues        int64
	sum, min, max, last float64
	h                   *hdrhistogram.Histogram // trend, value*1000 as integer
}

// extras holds what the metrics store has no place for: group results and
// custom metrics. It is safe for concurrent use.
type extras struct {
	mu     sync.Mutex
	groups map[gkey]*groupAgg
	custom map[string]*customAgg
	order  []string
	notes  map[string]int64
}

func newExtras(t *spec.Test) *extras {
	e := &extras{groups: map[gkey]*groupAgg{}, custom: map[string]*customAgg{}, notes: map[string]int64{}}
	for _, m := range t.Metrics {
		c := &customAgg{kind: m.Kind, min: math.Inf(1), max: math.Inf(-1)}
		if m.Kind == "trend" {
			c.h = hdrhistogram.New(0, int64(1e15), 3)
		}
		e.custom[m.Name] = c
		e.order = append(e.order, m.Name)
	}
	return e
}

func (e *extras) group(scenario, group string, d time.Duration, failed bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	k := gkey{scenario, group}
	g := e.groups[k]
	if g == nil {
		g = &groupAgg{h: hdrhistogram.New(1000, int64(time.Hour), 3)}
		e.groups[k] = g
	}
	g.count++
	if failed {
		g.failed++
		return
	}
	v := int64(d)
	if v < 1000 {
		v = 1000
	}
	if v > int64(time.Hour) {
		v = int64(time.Hour)
	}
	_ = g.h.RecordValue(v)
}

func (e *extras) note(f string, a ...any) {
	e.mu.Lock()
	e.notes[fmt.Sprintf(f, a...)]++
	e.mu.Unlock()
}

// value records v (and ok for rate metrics) on the named metric.
func (e *extras) value(name string, v float64, ok bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	c := e.custom[name]
	if c == nil {
		return
	}
	c.count++
	c.sum += v
	c.last = v
	if v < c.min {
		c.min = v
	}
	if v > c.max {
		c.max = v
	}
	if ok {
		c.trues++
	}
	if c.h != nil {
		x := v * 1000
		if x < 0 {
			x = 0
		}
		if x > 1e15 {
			x = 1e15
		}
		_ = c.h.RecordValue(int64(x))
	}
}

func (e *extras) groupStats() []GroupStats {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []GroupStats
	for k, g := range e.groups {
		out = append(out, GroupStats{Scenario: k.scenario, Group: k.group, Count: g.count, Failed: g.failed, Duration: histDist(g.h)})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Scenario != out[j].Scenario {
			return out[i].Scenario < out[j].Scenario
		}
		return out[i].Group < out[j].Group
	})
	return out
}

func histDist(h *hdrhistogram.Histogram) metrics.Dist {
	if h.TotalCount() == 0 {
		return metrics.Dist{}
	}
	return metrics.Dist{Min: h.Min(), Max: h.Max(), Mean: int64(h.Mean()),
		P50: h.ValueAtQuantile(50), P90: h.ValueAtQuantile(90), P95: h.ValueAtQuantile(95),
		P99: h.ValueAtQuantile(99), P999: h.ValueAtQuantile(99.9)}
}

func (e *extras) customStats() []CustomStats {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []CustomStats
	for _, name := range e.order {
		c := e.custom[name]
		cs := CustomStats{Name: name, Kind: c.kind, Count: c.count, Sum: c.sum}
		if c.count > 0 {
			cs.Min, cs.Max, cs.Last, cs.Mean = c.min, c.max, c.last, c.sum/float64(c.count)
			cs.Rate = float64(c.trues) / float64(c.count)
		}
		if c.h != nil && c.h.TotalCount() > 0 {
			q := func(p float64) float64 { return float64(c.h.ValueAtQuantile(p)) / 1000 }
			cs.P50, cs.P90, cs.P95, cs.P99, cs.P999 = q(50), q(90), q(95), q(99), q(99.9)
		}
		out = append(out, cs)
	}
	return out
}

func (e *extras) noteList() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []string
	for n, c := range e.notes {
		if c > 1 {
			n = fmt.Sprintf("%s (%d times)", n, c)
		}
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// evalExtra judges a threshold on a custom metric or a group metric.
// handled is false when the threshold names neither.
func (e *extras) evalExtra(t spec.Threshold, elapsed float64) (res ThresholdResult, handled bool) {
	res = ThresholdResult{Threshold: t}
	ms := func(ns int64) float64 { return float64(ns) / float64(time.Millisecond) }
	switch t.Metric {
	case "group_duration", "group_failed":
		e.mu.Lock()
		merged := hdrhistogram.New(1000, int64(time.Hour), 3)
		var count, failed int64
		for k, g := range e.groups {
			if (t.Scenario != "" && k.scenario != t.Scenario) || (t.Step != "" && k.group != t.Step) {
				continue
			}
			count += g.count
			failed += g.failed
			merged.Merge(g.h)
		}
		e.mu.Unlock()
		if t.Metric == "group_failed" {
			if t.Agg == "count" {
				res.Actual = float64(failed)
			} else if count > 0 {
				res.Actual = float64(failed) / float64(count)
			}
			res.NoData = count == 0
		} else {
			d := histDist(merged)
			res.Actual, _ = distValue(d, t.Agg)
			_ = ms
			res.Unit = "ms"
			res.NoData = merged.TotalCount() == 0
		}
		judge(&res)
		return res, true
	}
	e.mu.Lock()
	c := e.custom[t.Metric]
	if c == nil {
		e.mu.Unlock()
		return res, false
	}
	defer e.mu.Unlock()
	switch c.kind {
	case "counter":
		switch t.Agg {
		case "rate":
			if elapsed > 0 {
				res.Actual = c.sum / elapsed
			}
		case "count":
			res.Actual = float64(c.count)
		default:
			res.Actual = c.sum
		}
	case "gauge":
		switch t.Agg {
		case "min":
			res.Actual = c.min
		case "max":
			res.Actual = c.max
		case "avg":
			if c.count > 0 {
				res.Actual = c.sum / float64(c.count)
			}
		default:
			res.Actual = c.last
		}
	case "rate":
		if t.Agg == "count" {
			res.Actual = float64(c.count)
		} else if c.count > 0 {
			res.Actual = float64(c.trues) / float64(c.count)
		}
	case "trend":
		q := func(p float64) float64 { return float64(c.h.ValueAtQuantile(p)) / 1000 }
		switch t.Agg {
		case "p50":
			res.Actual = q(50)
		case "p90":
			res.Actual = q(90)
		case "p95":
			res.Actual = q(95)
		case "p99":
			res.Actual = q(99)
		case "p999":
			res.Actual = q(99.9)
		case "min":
			res.Actual = c.min
		case "max":
			res.Actual = c.max
		case "avg":
			if c.count > 0 {
				res.Actual = c.sum / float64(c.count)
			}
		case "count":
			res.Actual = float64(c.count)
		}
	}
	res.NoData = c.count == 0
	judge(&res)
	return res, true
}

func judge(res *ThresholdResult) {
	t := res.Threshold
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
	if res.NoData {
		res.Pass = false
	}
}
