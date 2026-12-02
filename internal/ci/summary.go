// Package ci turns a finished run into a pass/fail verdict for pipelines:
// threshold evaluation, JUnit output, and run-to-run regression gating.
package ci

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
)

// Metric is the aggregate of one metric over a run. Latency values are in
// milliseconds. Rate is a ratio 0..1 for failure-type metrics, or per second
// for throughput metrics; Count is the number of samples.
type Metric struct {
	Count float64 `json:"count"`
	Rate  float64 `json:"rate"`
	Min   float64 `json:"min"`
	Max   float64 `json:"max"`
	Avg   float64 `json:"avg"`
	Med   float64 `json:"med"`
	P90   float64 `json:"p90"`
	P95   float64 `json:"p95"`
	P99   float64 `json:"p99"`
	P999  float64 `json:"p99_9"`
}

// Summary is the machine-readable result of a run (the JSON report).
type Summary struct {
	Name     string            `json:"name"`
	Started  string            `json:"started,omitempty"`
	Duration float64           `json:"duration_s"`
	Metrics  map[string]Metric `json:"metrics"`
	// Warnings are things the verdict does not say, such as a high failure
	// rate that no threshold judged.
	Warnings []string `json:"warnings,omitempty"`
	// Knee is where an aborted ramp broke: the achieved rate, VUs and elapsed
	// seconds when the abort_on_fail threshold tripped.
	Knee *Knee `json:"knee,omitempty"`
	// Interrupted marks a run that was stopped before its planned end. Its
	// numbers are partial, so the gate fails it whatever the thresholds say.
	Interrupted bool `json:"interrupted,omitempty"`
}

// Knee is the breaking point of a ramping run.
type Knee struct {
	Rate      float64 `json:"rate"`
	VUs       int     `json:"vus"`
	At        float64 `json:"at_s"`
	Threshold string  `json:"threshold"`
}

// LoadSummary reads a Summary from a JSON file.
func LoadSummary(path string) (*Summary, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var s Summary
	if err := json.Unmarshal(b, &s); err != nil {
		var ute *json.UnmarshalTypeError
		if errors.As(err, &ute) {
			return nil, fmt.Errorf("%s: this is not a run summary (expected a JSON object written by `classload run -summary-json`, found %s)", path, ute.Value)
		}
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if len(s.Metrics) == 0 {
		return nil, fmt.Errorf("%s: no metrics in summary", path)
	}
	return &s, nil
}

func (s *Summary) names() []string {
	n := make([]string, 0, len(s.Metrics))
	for k := range s.Metrics {
		n = append(n, k)
	}
	sort.Strings(n)
	return n
}

// stat picks an aggregate by name: avg, min, max, med, count, rate, p(N).
func (m Metric) stat(name string) (float64, bool) {
	if v, ok := aggStat[name]; ok {
		name = v
	}
	switch name {
	case "avg":
		return m.Avg, true
	case "min":
		return m.Min, true
	case "max":
		return m.Max, true
	case "med":
		return m.Med, true
	case "count":
		return m.Count, true
	case "rate":
		return m.Rate, true
	case "p(90)":
		return m.P90, true
	case "p(95)":
		return m.P95, true
	case "p(99)":
		return m.P99, true
	case "p(99.9)":
		return m.P999, true
	}
	return 0, false
}
