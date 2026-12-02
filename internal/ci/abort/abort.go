// Package abort decides when a running test should stop because an
// abort_on_fail threshold keeps failing. It imports only spec so the engine
// can use it without a cycle.
package abort

import (
	"time"

	"github.com/lumiocraft/classload/internal/spec"
)

// Value looks up the current value of a threshold's metric. ok=false means
// the metric has no data yet; count is the number of samples behind it.
type Value func(t spec.Threshold) (v float64, count float64, ok bool)

// Watcher stops a run once a rule has failed continuously for Grace and at
// least MinSamples were seen (a cold start is not a verdict). A recovery
// resets the timer.
type Watcher struct {
	Grace      time.Duration
	MinSamples float64
	since      map[int]time.Time
}

func holds(v float64, op string, want float64) bool {
	switch op {
	case "<":
		return v < want
	case "<=":
		return v <= want
	case ">":
		return v > want
	case ">=":
		return v >= want
	case "==":
		return v == want
	case "!=":
		return v != want
	}
	return true // unknown operator: scenario validation rejects it, never abort here
}

// Check returns the index of the threshold that should abort the run, or -1.
func (w *Watcher) Check(ts []spec.Threshold, val Value, now time.Time) int {
	if w.since == nil {
		w.since = map[int]time.Time{}
	}
	for i, t := range ts {
		if !t.AbortOn {
			continue
		}
		v, n, ok := val(t)
		if !ok || n < w.MinSamples || holds(v, t.Op, t.Value) {
			delete(w.since, i)
			continue
		}
		s, seen := w.since[i]
		if !seen {
			w.since[i], s = now, now
		}
		if now.Sub(s) >= w.Grace {
			return i
		}
	}
	return -1
}
