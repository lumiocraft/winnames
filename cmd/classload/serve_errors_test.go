package main

// Event errors map + p99_9: the dashboard's Responses panel splits failures
// by kind from Event.Errors, and the latency series gains p99.9.

import (
	"fmt"
	"testing"
	"time"

	"github.com/lumiocraft/classload/internal/engine"
	"github.com/lumiocraft/classload/internal/metrics"
	"github.com/lumiocraft/classload/internal/spec"
)

func TestEventErrorsAndP999(t *testing.T) {
	store := metrics.NewStore()
	now := time.Now()
	for i := 0; i < 100; i++ {
		store.Record(metrics.Sample{Scenario: "s", Step: "a", Intended: now, Start: now,
			End: now.Add(time.Duration(10+i%90) * time.Millisecond), Status: 200})
	}
	store.Record(metrics.Sample{Scenario: "s", Step: "a", Intended: now, Start: now, End: now, Err: metrics.ErrTimeout})
	store.Record(metrics.Sample{Scenario: "s", Step: "a", Intended: now, Start: now, End: now, Err: metrics.ErrDial})
	store.Record(metrics.Sample{Scenario: "s", Step: "a", Intended: now, Start: now, End: now, Status: 503, Err: metrics.ErrStatus})
	store.Record(metrics.Sample{Scenario: "s", Step: "a", Intended: now, Start: now, End: now, Status: 200, Err: metrics.ErrCheck})

	c := &serveCtl{}
	e := c.event(engine.Tick{T: now, State: engine.StateRunning, P999: 95 * time.Millisecond, Dropped: 3}, &spec.Test{}, store)

	if e.P999 != 95 {
		t.Errorf("p99_9 %v, want 95", e.P999)
	}
	for kind, want := range map[string]int64{"timeout": 1, "dial": 1, "check": 1, "dropped": 3} {
		if e.Errors[kind] != want {
			t.Errorf("errors[%q] %d, want %d (full map: %v)", kind, e.Errors[kind], want, e.Errors)
		}
	}
	if _, ok := e.Errors["status"]; ok {
		t.Error("status must stay in codes, not errors (full map: " + fmt.Sprint(e.Errors) + ")")
	}
	if _, ok := e.Errors[""]; ok {
		t.Error("errors must not carry the empty kind")
	}
}

func TestEventErrorsOmittedWhenClean(t *testing.T) {
	store := metrics.NewStore()
	now := time.Now()
	store.Record(metrics.Sample{Scenario: "s", Step: "a", Intended: now, Start: now, End: now.Add(5 * time.Millisecond), Status: 200})
	c := &serveCtl{}
	e := c.event(engine.Tick{T: now, State: engine.StateRunning}, &spec.Test{}, store)
	if e.Errors != nil {
		t.Errorf("clean run must omit errors, got %v", e.Errors)
	}
}
