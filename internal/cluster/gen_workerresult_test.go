package cluster

// WorkerResult carries the worker's generator self-monitoring through from
// its latest tick, so the dashboard can show the gen strip in cluster runs.

import (
	"testing"
	"time"

	"github.com/lumiocraft/classload/internal/engine"
	"github.com/lumiocraft/classload/internal/metrics"
)

func TestBuildWorkersCarriesGenStats(t *testing.T) {
	p := &peer{
		url:    "https://w1:7070",
		info:   Info{ID: "w1"},
		state:  StateRunning,
		export: metrics.Export{},
		tick: engine.Tick{VUs: 4, RPS: 120, P95: 30 * time.Millisecond, ErrPct: 0.5,
			GenCPU: 71.5, GenRSSMB: 180, GenFDs: 64, GenGoroutines: 210,
			Saturated: true, SaturateReason: "CPU over 90% for 3s"},
	}
	ws, degraded := buildWorkers([]*peer{p}, 0)
	if degraded {
		t.Error("one running worker must not degrade the run")
	}
	w := ws[0]
	if w.GenCPU != 71.5 || w.GenRSSMB != 180 || w.GenFDs != 64 || w.GenGoroutines != 210 {
		t.Errorf("gen fields: %+v", w)
	}
	if !w.Saturated || w.SaturateReason != "CPU over 90% for 3s" {
		t.Errorf("saturated %v reason %q", w.Saturated, w.SaturateReason)
	}
}
