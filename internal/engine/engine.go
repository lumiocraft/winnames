// Package engine runs a spec.Test: it expands workloads into virtual users or
// arrival schedules, drives the transports, applies think time, extracts and
// checks, feeds the metrics store and enforces thresholds and safety caps.
//
// Timing rule (coordinated omission): every request carries the time it was
// supposed to start (Sample.Intended). The closed model sets Intended=Start.
// The open model fixes Intended from the arrival schedule, so queueing delay
// when the system or the generator falls behind shows up in Response latency
// instead of being silently dropped.
package engine

import (
	"context"
	"errors"
	"time"

	"github.com/lumiocraft/classload/internal/metrics"
	"github.com/lumiocraft/classload/internal/proto"
	"github.com/lumiocraft/classload/internal/safety"
	"github.com/lumiocraft/classload/internal/spec"
)

// ErrNotImplemented marks skeleton pieces that a builder still has to fill in.
var ErrNotImplemented = errors.New("not implemented")

// State of a run, shared with dashboards.
type State string

const (
	StateIdle    State = "idle"
	StateRunning State = "running"
	StateDone    State = "done"
	StateAborted State = "aborted"
)

// Config is everything a run needs besides the test itself.
type Config struct {
	Test       *spec.Test
	Options    safety.Options             // the same options given to safety.Check
	Decision   safety.Decision            // from safety.Check; Run refuses a Decision with Problems
	Transports map[string]proto.Transport // keyed by Transport.Name()
	Store      *metrics.Store             // nil means a new one
	Feeders    map[string]Feeder          // keyed by spec.Feeder.Name
	Seed       int64                      // 0 means time-based
	OnTick     func(Tick)                 // called about once per second; must not block
	Clock      func() time.Time           // nil means time.Now
}

// Feeder hands out data rows to iterations (CSV and JSON loaders implement it).
type Feeder interface {
	// Next returns the fields for the next iteration; ok=false means exhausted (queue strategy).
	Next(vu int) (row map[string]string, ok bool)
}

// Tick is the live view the dashboard and the CLI progress line read.
type Tick struct {
	T                   time.Time
	Elapsed             time.Duration
	State               State
	VUs                 int
	RPS                 float64
	ErrPct              float64
	P50, P95, P99, P999 time.Duration // response (corrected) latency over the last interval
	P95Service          time.Duration // uncorrected service p95 over the last interval
	Total               int64
	Dropped             int64

	// Generator self-monitoring (see genstats.go).
	GenCPU         float64 // percent of all cores; -1 when unknown
	GenRSSMB       float64
	GenFDs         int // -1 when unknown
	GenGoroutines  int
	Saturated      bool   // generator cannot sustain the requested load
	SaturateReason string // why Saturated is set
}

// Window is the number of seconds the recorded samples cover: the wall time
// minus the discarded warm-up. Request rates divide by this, never by the wall
// time, or a warm-up makes every rate look too low.
func (r *Result) Window() float64 {
	// The wall clock runs past the last sample through the graceful-stop
	// tail, so the window ends at the last recorded sample instead: a 5s
	// run that takes 5.3s to wind down still divides by 5s.
	end := r.Ended
	if le := r.Snapshot.LastEnd; !le.IsZero() && le.Before(end) {
		end = le
	}
	w := end.Sub(r.Started).Seconds() - r.Warmup.Seconds()
	if w <= 0 {
		return r.Ended.Sub(r.Started).Seconds()
	}
	return w
}

// KneeInfo is where a ramping run broke: the load at the moment an
// abort_on_fail threshold first failed. The breakpoint profile exists to find
// this point; any aborted ramp gets one.
type KneeInfo struct {
	Rate      float64       // achieved requests per second at the knee
	VUs       int           // active virtual users at the knee
	At        time.Duration // elapsed since the run started
	Threshold string        // the threshold that failed
}

// Result is what Run returns when the run ends.
type Result struct {
	State      State
	Started    time.Time
	Ended      time.Time
	Snapshot   metrics.Snapshot
	Thresholds []ThresholdResult
	AbortedBy  string        // threshold description when a run was aborted
	Knee       *KneeInfo     // where the run broke; nil when it finished or was stopped by hand
	Warmup     time.Duration // samples in the first Warmup are discarded, so rates divide by Window
	// Groups, Custom and Notes carry what the metrics store has no place for:
	// group (transaction) results, declared custom metrics, and things the
	// user should know (a record that found no value, a failed teardown step).
	Groups []GroupStats
	Custom []CustomStats
	Notes  []string
	// ErrCauses holds the first error message seen per transport error kind
	// ("dial", "timeout", ...), so a report can name the cause.
	ErrCauses map[string]string
}

// ThresholdResult is the verdict on one spec.Threshold.
type ThresholdResult struct {
	Threshold spec.Threshold
	Actual    float64
	Unit      string // "ms", "%", ""
	Pass      bool
	Invalid   string // set when the metric or aggregate is unknown: the threshold fails
	NoData    bool   // no samples to judge: counts as a failure at the end of a run
	// Pending marks a threshold inside its first second of samples, too early
	// for a verdict. It never aborts a run and shows as pending, not failed;
	// the final evaluation clears it.
	Pending bool
}

// Interrupted reports a run the user (or a stop signal) ended before its
// planned end. Its numbers cover only part of the workload.
func (r Result) Interrupted() bool {
	return r.State != StateAborted && r.AbortedBy == "stopped by user"
}

// Passed reports whether the run succeeded: not aborted, not cut short and no
// threshold failed. A run stopped early is never a pass, because a CI job
// that was cancelled must not look green.
func (r Result) Passed() bool {
	if r.State == StateAborted || r.Interrupted() {
		return false
	}
	for _, t := range r.Thresholds {
		if !t.Pass {
			return false
		}
	}
	return true
}

// Run executes the test until its workloads finish, ctx is cancelled or a
// threshold with AbortOn fails. The first implementation is in run.go.
func Run(ctx context.Context, cfg Config) (*Result, error) {
	return run(ctx, cfg)
}
