package cluster

import (
	"time"

	"github.com/lumiocraft/classload/internal/engine"
	"github.com/lumiocraft/classload/internal/metrics"
	"github.com/lumiocraft/classload/internal/spec"
)

// ProtocolVersion must match on both sides.
const ProtocolVersion = 1

// Worker states. StateLost is only ever set by the coordinator.
const (
	StatePending = "pending"
	StateRunning = "running"
	StateDone    = "done"
	StateStopped = "stopped"
	StateError   = "error"
	StateLost    = "lost"
)

// RunRequest asks a worker to run its share.
type RunRequest struct {
	RunID   string    `json:"run_id"`
	Test    spec.Test `json:"test"`               // this worker's share, already split
	YesHost string    `json:"yes_host,omitempty"` // the host the user typed to confirm a non-local target
	Seed    int64     `json:"seed,omitempty"`
	Index   int       `json:"index"`
	Count   int       `json:"count"`
	StartAt int64     `json:"start_at"` // unix nanoseconds on the worker's clock
}

// Status is a worker's answer to a poll.
type Status struct {
	RunID  string         `json:"run_id"`
	State  string         `json:"state"`
	Error  string         `json:"error,omitempty"`
	Export metrics.Export `json:"export"` // cumulative
	Tick   engine.Tick    `json:"tick"`
}

// Info is a worker's answer to the first call.
type Info struct {
	Protocol int     `json:"protocol"`
	ID       string  `json:"id"`
	Version  string  `json:"version"`
	Now      int64   `json:"now"` // unix nanoseconds, worker clock
	MaxVUs   int     `json:"max_vus"`
	MaxRate  float64 `json:"max_rate"`
	MaxRPS   float64 `json:"max_rps"`
	MaxTime  string  `json:"max_run_time"`
	Busy     bool    `json:"busy"`
}

var _ = time.Second
