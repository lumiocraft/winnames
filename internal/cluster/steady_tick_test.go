package cluster

import (
	"testing"
	"time"

	"github.com/lumiocraft/classload/internal/engine"
)

func TestShortWindowTickCarriesSustainedRate(t *testing.T) {
	full := engine.Tick{RPS: 14000, ErrPct: 0.5, P95: 20 * time.Millisecond, Total: 100}
	lumpy := engine.Tick{RPS: 22526, ErrPct: 9, P95: 300 * time.Millisecond, Total: 107, State: engine.StateDone}
	got, last := steadyTick(true, lumpy, full)
	if got.RPS != 14000 || got.ErrPct != 0.5 || got.P95 != 20*time.Millisecond {
		t.Fatalf("short tick kept the lumpy rate: %+v", got)
	}
	if got.Total != 107 || got.State != engine.StateDone {
		t.Fatalf("totals and state must stay current: %+v", got)
	}
	if last.RPS != 14000 {
		t.Fatalf("last changed by a short tick: %+v", last)
	}
	got, last = steadyTick(false, full, engine.Tick{})
	if got.RPS != 14000 || last.RPS != 14000 {
		t.Fatalf("full tick not passed through: %+v %+v", got, last)
	}
}
