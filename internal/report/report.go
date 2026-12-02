// Package report writes the results of a run: a self-contained HTML page,
// JSON, CSV and JUnit, and compares a run against a baseline.
package report

import (
	"errors"
	"io"
)

var ErrNotImplemented = errors.New("not implemented")

// Writer renders a finished run. Implementations: html, json, csv, junit.
type Writer interface {
	Name() string // "html", "json", "csv", "junit"
	Ext() string  // file extension without dot
	Write(w io.Writer, doc *RunDoc) error
}

// RunDoc is the single run-JSON document the HTML report, the JSON export and
// the comparison use. Field names match the data block of the report design.
type RunDoc struct {
	// Gate contract (ci summary shape): one document serves the gate,
	// the JSON export and the report. Name/DurationS mirror Meta on
	// purpose so the top-level keys match the gate verbatim.
	Name      string            `json:"name"`
	DurationS float64           `json:"duration_s"`
	Metrics   map[string]Metric `json:"metrics"`

	Meta       Meta           `json:"meta"`
	KPIs       []KPI          `json:"kpis"`
	Latency    LatencySeries  `json:"latency"`
	RPS        []float64      `json:"rps"`
	Hist       []int64        `json:"hist"`
	HistLabels []string       `json:"histLabels"`
	Thresholds []ThresholdRow `json:"thresholds"`
	Steps      []StepRow      `json:"steps,omitempty"`
	Compare    []CompareRow   `json:"compare,omitempty"`
}

// Meta describes the run so a report is self-explanatory later.
type Meta struct {
	Name        string   `json:"name"`
	Target      string   `json:"target"`
	Version     string   `json:"version"`
	Started     string   `json:"started"` // RFC 3339
	Ended       string   `json:"ended"`   // RFC 3339
	DurationSec float64  `json:"durationSec"`
	Passed      bool     `json:"passed"`
	State       string   `json:"state"`
	RaisedCaps  []string `json:"raised_caps,omitempty"`
	Warnings    []string `json:"warnings,omitempty"` // e.g. generator bottleneck
}

type KPI struct {
	Label string `json:"label"`
	Value string `json:"value"`
	Unit  string `json:"unit,omitempty"`
	Delta *Delta `json:"delta,omitempty"`
}

type Delta struct {
	Text string `json:"text"`
	Cls  string `json:"cls"` // neutral | up-bad | down-good | up-good | down-bad
}

// LatencySeries is aligned: index i of every slice is the same time bucket.
// Values are milliseconds. Response is corrected for coordinated omission;
// Service is the uncorrected view and is shown beside it.
type LatencySeries struct {
	P50        []float64 `json:"p50"`
	P95        []float64 `json:"p95"`
	P99        []float64 `json:"p99"`
	VUs        []int     `json:"vus"`
	Labels     []string  `json:"labels"`
	ServiceP95 []float64 `json:"service_p95,omitempty"`
}

type ThresholdRow struct {
	Check  string `json:"check"`
	Expr   string `json:"expr"`
	Actual string `json:"actual"`
	Pass   bool   `json:"pass"`
}

type StepRow struct {
	Scenario string  `json:"scenario"`
	Step     string  `json:"step"`
	Count    int64   `json:"count"`
	Failed   int64   `json:"failed"`
	P50      float64 `json:"p50"`    // ms, response latency
	P95      float64 `json:"p95"`    // ms, response latency
	P99      float64 `json:"p99"`    // ms, response latency
	Max      float64 `json:"max"`    // ms, response latency
	SvcP95   float64 `json:"svcP95"` // ms, uncorrected
}

type CompareRow struct {
	Label  string `json:"label"`
	Base   string `json:"base"`
	Now    string `json:"now"`
	Change string `json:"change"`
	Cls    string `json:"cls"`
}

// Metric mirrors the gate summary's per-metric aggregate (field names
// identical) so the run document is a superset of it. Latency-ish values
// are milliseconds; Rate is per second or a 0-1 ratio by convention of
// the metric name.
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

// Standard metric keys in RunDoc.Metrics.
const (
	MetricLatency    = "latency_ms"             // response latency, CO-corrected
	MetricLatencySvc = "latency_ms_uncorrected" // service latency, uncorrected
	MetricRequests   = "requests"
	MetricFailures   = "failures" // rate is the failure ratio 0..1
	MetricBytesIn    = "bytes_in"
)
