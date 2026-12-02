// Package dashboard serves the embedded live web UI.
//
// Contract with the UI (single embedded dashboard/index.html):
//
//	GET  /events      Server-Sent Events, one "data: <Event JSON>" about every second
//	GET  /api/state   the latest Event as JSON (for first paint and polling fallback)
//	POST /api/run     body: optional run request JSON; starts a run (409 if running)
//	POST /api/stop    stops the current run gracefully
//	GET  /api/result  the final RunDoc JSON of the last finished run (404 before)
//
// The server binds to 127.0.0.1 by default. Any other bind address needs
// --listen explicitly and prints a warning, because /api/run sends traffic.
package dashboard

import (
	"context"
	"errors"
)

var ErrNotImplemented = errors.New("not implemented")

// Errors a Controller returns so the server can answer with the right status.
var (
	ErrBusy    = errors.New("a run is already active") // 409
	ErrRefused = errors.New("refused by safety")       // 403, wrap it with the reason
	ErrInvalid = errors.New("invalid test or request") // 422, wrap it with the reason
	ErrNoRun   = errors.New("no run is active")        // 409 on stop
)

// Event is one live sample for the UI. Latencies are milliseconds of response
// (corrected) latency over the last interval. T is Unix milliseconds.
type Event struct {
	T       int64   `json:"t"`
	State   string  `json:"state"` // idle | running | done | aborted
	VUs     int     `json:"vus"`
	RPS     float64 `json:"rps"`
	Err     float64 `json:"err"` // percent
	P50     float64 `json:"p50"`
	P95     float64 `json:"p95"`
	P99     float64 `json:"p99"`
	Total   int64   `json:"total"`
	Dropped int64   `json:"dropped"`
	Elapsed float64 `json:"elapsed"` // seconds
	Message string  `json:"message,omitempty"`

	// Optional extras the UI draws when present (added by the dashboard owner).
	P95Service float64            `json:"p95_service,omitempty"` // uncorrected view
	Codes      map[string]float64 `json:"codes,omitempty"`       // cumulative: 2xx 3xx 4xx 5xx fail
	Hist       []float64          `json:"hist,omitempty"`        // cumulative counts, 22 buckets, 1 ms * 1.42^i
	Warn       string             `json:"warn,omitempty"`        // e.g. generator bottleneck

	// Thresholds is the live verdict on each spec.Threshold (engine mode).
	Thresholds []ThresholdLive `json:"thresholds,omitempty"`

	// Workers is the per-worker view of a cluster run. The panel shows only when it is non-empty.
	Workers []WorkerLive `json:"workers,omitempty"`

	// Errors counts failures by kind, cumulative: dial, timeout, reset, fd, network, dropped, check.
	// When present the Responses panel shows transport classes instead of one "fail" row.
	Errors map[string]int64 `json:"errors,omitempty"`
	P999   float64          `json:"p99_9,omitempty"` // ms

	// Generator self-monitoring. Pointers so a real zero shows and absence hides the strip.
	GenCPU        *float64 `json:"gen_cpu,omitempty"`
	GenRSSMB      *float64 `json:"gen_rss_mb,omitempty"`
	GenFDs        *int     `json:"gen_fds,omitempty"`
	GenGoroutines *int     `json:"gen_goroutines,omitempty"`
	Saturated     bool     `json:"saturated,omitempty"`
	SaturateWhy   string   `json:"saturate_reason,omitempty"`
}

// WorkerLive is one cluster worker as the controller last saw it.
type WorkerLive struct {
	URL           string  `json:"url"`
	ID            string  `json:"id"`
	State         string  `json:"state"` // pending|running|done|stopped|error|lost
	Error         string  `json:"error,omitempty"`
	Requests      int64   `json:"requests"`
	Failed        int64   `json:"failed"`
	AvgRPS        float64 `json:"avg_rps"`
	ClockOffsetMS float64 `json:"clock_offset_ms"`
	Skew          string  `json:"skew,omitempty"`
	SkewFlag      bool    `json:"skew_flag,omitempty"`
	VUs           int     `json:"vus"`
	RPS           float64 `json:"rps"`
	P95MS         float64 `json:"p95_ms"`
	ErrPct        float64 `json:"err_pct"`

	// Generator self-monitoring for this worker; zero means no data.
	GenCPU        float64 `json:"gen_cpu,omitempty"`
	GenRSSMB      float64 `json:"gen_rss_mb,omitempty"`
	GenFDs        int     `json:"gen_fds,omitempty"`
	GenGoroutines int     `json:"gen_goroutines,omitempty"`
	Saturated     bool    `json:"saturated,omitempty"`
	SaturateWhy   string  `json:"saturate_reason,omitempty"`
}

// ThresholdLive is one threshold's current value and verdict.
type ThresholdLive struct {
	Name   string  `json:"name"`
	Pass   bool    `json:"pass"`
	Actual float64 `json:"actual"`
	Unit   string  `json:"unit,omitempty"`
	// Pending marks a threshold with no samples yet; the UI shows it neutral, not as a failure.
	Pending bool `json:"pending,omitempty"`
}

// RunRequest is the optional body of POST /api/run. The UI sends YAML built
// from its controls (visible in its "Test file" panel).
type RunRequest struct {
	TestFile string `json:"test_file,omitempty"`
	YAML     string `json:"yaml,omitempty"`
}

// Controller is what the CLI wires in: the engine side of the dashboard.
// Start must run scenario validation and safety.Check itself and return
// ErrInvalid or ErrRefused (wrapped with the reason) before sending traffic.
type Controller interface {
	Start(ctx context.Context, req RunRequest) error
	Stop() error
	// Result returns the last finished run's RunDoc JSON, or false.
	Result() ([]byte, bool)
}

// Adjuster is optional. A Controller that implements it lets the UI change the
// VU target of a running test (POST /api/adjust {"vus": N}). It must enforce the
// safety caps itself and return ErrRefused (403), ErrNoRun (409) or ErrInvalid (422).
type Adjuster interface {
	Adjust(vus int) error
}

// Server is implemented by the dashboard builder.
type Server interface {
	// Publish feeds the latest Event to every SSE client.
	Publish(Event)
	// ListenAndServe blocks until ctx is cancelled.
	ListenAndServe(ctx context.Context, addr string) error
}
