package main

// Cluster runs: the generator strip on the merged Event aggregates the
// per-worker gen stats.

import (
	"testing"

	"github.com/lumiocraft/classload/internal/dashboard"
)

func TestMergeWorkerGen(t *testing.T) {
	var e dashboard.Event
	ws := []dashboard.WorkerLive{
		{ID: "a", GenCPU: 40, GenRSSMB: 100, GenFDs: 20, GenGoroutines: 60},
		{ID: "b", GenCPU: 95, GenRSSMB: 250, GenFDs: 900, GenGoroutines: 300, Saturated: true, SaturateWhy: "fd soft limit at 90%"},
		{ID: "c"}, // no gen sample yet
	}
	mergeWorkerGen(&e, ws)
	if e.GenCPU == nil || *e.GenCPU != 95 {
		t.Errorf("gen_cpu %v, want max 95", e.GenCPU)
	}
	if e.GenRSSMB == nil || *e.GenRSSMB != 250 {
		t.Errorf("gen_rss_mb %v, want max 250", e.GenRSSMB)
	}
	if e.GenFDs == nil || *e.GenFDs != 900 {
		t.Errorf("gen_fds %v, want max 900", e.GenFDs)
	}
	if e.GenGoroutines == nil || *e.GenGoroutines != 300 {
		t.Errorf("gen_goroutines %v, want max 300", e.GenGoroutines)
	}
	if !e.Saturated || e.SaturateWhy != "b: fd soft limit at 90%" {
		t.Errorf("saturated %v why %q, want b's reason prefixed with its id", e.Saturated, e.SaturateWhy)
	}
}

func TestMergeWorkerGenHiddenUntilSampled(t *testing.T) {
	var e dashboard.Event
	mergeWorkerGen(&e, []dashboard.WorkerLive{{ID: "a"}, {ID: "b"}})
	if e.GenCPU != nil || e.GenRSSMB != nil || e.GenFDs != nil || e.GenGoroutines != nil {
		t.Error("strip must stay hidden until a worker reports gen stats")
	}
	if e.Saturated {
		t.Error("no samples, not saturated")
	}
}
