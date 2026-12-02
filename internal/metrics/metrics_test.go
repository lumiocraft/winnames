package metrics

import (
	"testing"
	"time"
)

func TestPercentilesAndCorrection(t *testing.T) {
	m := NewStore()
	t0 := time.Now()
	for i := 1; i <= 1000; i++ {
		d := time.Duration(i) * time.Millisecond
		m.Record(Sample{Scenario: "s", Step: "a", Intended: t0, Start: t0, End: t0.Add(d), Status: 200})
	}
	// one slow request that also waited 2s in the queue: response must show it, service must not
	m.Record(Sample{Scenario: "s", Step: "a", Intended: t0, Start: t0.Add(2 * time.Second), End: t0.Add(2*time.Second + 10*time.Millisecond), Status: 200})
	s := m.Snapshot()
	if s.Total.Count != 1001 {
		t.Fatalf("count %d", s.Total.Count)
	}
	p50 := time.Duration(s.Total.Service.P50)
	if p50 < 495*time.Millisecond || p50 > 506*time.Millisecond {
		t.Errorf("p50 service %v", p50)
	}
	if time.Duration(s.Total.Response.Max) < 2*time.Second {
		t.Errorf("response max should include queueing delay, got %v", time.Duration(s.Total.Response.Max))
	}
	if time.Duration(s.Total.Service.Max) > 1100*time.Millisecond {
		t.Errorf("service max should not include queueing, got %v", time.Duration(s.Total.Service.Max))
	}
}

func TestFailuresHaveNoLatency(t *testing.T) {
	m := NewStore()
	now := time.Now()
	m.Record(Sample{Scenario: "s", Step: "a", Intended: now, Start: now, End: now.Add(time.Second), Err: ErrTimeout})
	m.Record(Sample{Scenario: "s", Step: "a", Intended: now, Start: now, End: now, Err: ErrDropped})
	s := m.Snapshot()
	if s.Total.Failed != 2 || s.Total.Dropped != 1 || s.Total.Service.Max != 0 {
		t.Errorf("%+v", s.Total)
	}
}
