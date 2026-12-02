package cluster

import (
	"testing"
	"time"
)

// The live rps divides the count delta by the DATA window, not the wall time
// between polls: a worker export arriving a poll late must not spike it.
func TestTickDtPrefersDataClock(t *testing.T) {
	t0 := time.Unix(1000, 0)
	// 1s between polls, but the merged data advanced 1.6s (a worker caught up):
	// the old wall-time window showed 1.6x the real rate.
	dt := tickDt(t0, t0.Add(time.Second), t0.Add(-time.Second), t0.Add(600*time.Millisecond))
	if dt != 1.6 {
		t.Errorf("dt %v, want the 1.6s data window", dt)
	}
	// No data clock yet: wall time.
	if dt := tickDt(t0, t0.Add(time.Second), time.Time{}, time.Time{}); dt != 1 {
		t.Errorf("dt %v, want 1s wall time", dt)
	}
	// A clock-skewed worker must not stretch the window: 30s of data in a 1s poll.
	if dt := tickDt(t0, t0.Add(time.Second), t0.Add(-time.Second), t0.Add(29*time.Second)); dt != 1 {
		t.Errorf("dt %v, want the 1s wall time (skew guard)", dt)
	}
	// No new data: keep the wall time, never divide by zero.
	if dt := tickDt(t0, t0.Add(time.Second), t0, t0); dt != 1 {
		t.Errorf("dt %v, want 1s wall time", dt)
	}
}
