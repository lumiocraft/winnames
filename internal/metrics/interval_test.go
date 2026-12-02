package metrics

import (
	"sync"
	"testing"
	"time"
)

// recordAt records one sample ending at a fixed offset into the run.
func recordAt(m *Store, off time.Duration, svc time.Duration, err ErrKind) {
	end := m.started.Add(off)
	m.Record(Sample{Scenario: "s", Step: "a", Intended: end.Add(-svc), Start: end.Add(-svc), End: end, Status: 200, Err: err})
}

func TestPerIntervalPercentiles(t *testing.T) {
	m := NewStore()
	// Second 0: fifty 10ms and fifty 100ms responses -> p50 ~10-100, p99 = 100.
	for i := 0; i < 50; i++ {
		recordAt(m, 100*time.Millisecond, 10*time.Millisecond, ErrNone)
		recordAt(m, 200*time.Millisecond, 100*time.Millisecond, ErrNone)
	}
	// Second 2: all 400ms, plus a timeout that must carry no sample.
	for i := 0; i < 20; i++ {
		recordAt(m, 2*time.Second, 400*time.Millisecond, ErrNone)
	}
	recordAt(m, 2*time.Second, 0, ErrTimeout)

	s := m.Snapshot()
	if len(s.Points) != 2 {
		t.Fatalf("points: %d, want 2 (seconds 0 and 2 have samples)", len(s.Points))
	}
	p0 := s.Points[0]
	if p0.P50Ns < 9e6 || p0.P50Ns > 101e6 {
		t.Errorf("second 0 p50 %v", time.Duration(p0.P50Ns))
	}
	if p0.P99Ns < 99e6 || p0.P99Ns > 101e6 {
		t.Errorf("second 0 p99 %v", time.Duration(p0.P99Ns))
	}
	if p0.P999Ns < 99e6 || p0.P999Ns > 101e6 {
		t.Errorf("second 0 p99.9 %v", time.Duration(p0.P999Ns))
	}
	if p0.SvcP95Ns == 0 {
		t.Error("second 0 SvcP95Ns empty")
	}
	p2 := s.Points[1] // second 2
	if p2.P95Ns < 399e6 || p2.P95Ns > 401e6 {
		t.Errorf("second 2 p95 %v", time.Duration(p2.P95Ns))
	}
	if p2.Failed != 1 {
		t.Errorf("second 2 failed %d, want 1 (timeout counted, not sampled)", p2.Failed)
	}
}

func TestBucketsGrid(t *testing.T) {
	m := NewStore()
	// 1ms, 10ms, 100ms land in distinct buckets; 30s clamps to the last.
	for _, d := range []time.Duration{time.Millisecond, 10 * time.Millisecond, 100 * time.Millisecond, 30 * time.Second} {
		recordAt(m, time.Second, d, ErrNone)
	}
	b := m.Buckets()
	if len(b) != NBuckets {
		t.Fatalf("buckets %d, want %d", len(b), NBuckets)
	}
	var total int64
	nonEmpty := 0
	for _, c := range b {
		total += c
		if c > 0 {
			nonEmpty++
		}
	}
	if total != 4 {
		t.Errorf("bucket total %d, want 4", total)
	}
	if nonEmpty != 4 {
		t.Errorf("non-empty buckets %d, want 4: %v", nonEmpty, b)
	}
	// Bucket 0 must hold the 1ms sample.
	if b[0] != 1 {
		t.Errorf("bucket 0 = %d, want 1", b[0])
	}
	// The last bucket must hold the clamped 30s sample.
	if b[NBuckets-1] != 1 {
		t.Errorf("last bucket = %d, want 1", b[NBuckets-1])
	}
	// Snapshot carries the same data.
	if s := m.Snapshot(); len(s.Hist) != NBuckets || s.Hist[0] != 1 {
		t.Errorf("snapshot hist: %v", s.Hist)
	}
	// Grid bounds match the dashboard: bucket i starts at 1.42^i ms.
	if got := BucketLowerMs(0); got != 1 {
		t.Errorf("lower 0 = %v", got)
	}
	if got := BucketLowerMs(10); got < 33.3 || got > 33.4 {
		t.Errorf("lower 10 = %v, want ~33.3", got)
	}
}

func TestExportMergeKeepsIntervalPercentiles(t *testing.T) {
	a, b := NewStore(), NewStore()
	for i := 0; i < 100; i++ {
		recordAt(a, time.Second, time.Duration(1+i)*time.Millisecond, ErrNone)
		recordAt(b, time.Second, time.Duration(101+i)*time.Millisecond, ErrNone)
	}
	merged := Merge(a.Export(), b.Export())
	snap := merged.Snapshot()
	if len(snap.Points) != 1 {
		t.Fatalf("merged points %d, want 1", len(snap.Points))
	}
	// The merged second holds 200 samples, 1..200ms: p50 around 100ms.
	p := snap.Points[0]
	if p.P50Ns < 95e6 || p.P50Ns > 105e6 {
		t.Errorf("merged p50 %v", time.Duration(p.P50Ns))
	}
	if p.P99Ns < 195e6 {
		t.Errorf("merged p99 %v", time.Duration(p.P99Ns))
	}
	if p.SvcP95Ns == 0 {
		t.Error("merged SvcP95Ns empty")
	}
	// Hist survives the merge too.
	var total int64
	for _, c := range snap.Hist {
		total += c
	}
	if total != 200 {
		t.Errorf("merged hist total %d, want 200", total)
	}
}

func TestStoreRace(t *testing.T) {
	m := NewStore()
	var wg sync.WaitGroup
	stop := make(chan struct{})
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; ; i++ {
				select {
				case <-stop:
					return
				default:
				}
				recordAt(m, time.Duration(i%5)*time.Second, time.Duration(1+i%100)*time.Millisecond, ErrNone)
				m.Iteration("s", true)
				m.Check(i%2 == 0)
				m.VUs("s", g)
			}
		}(g)
	}
	for i := 0; i < 200; i++ {
		_ = m.Snapshot()
		_ = m.Export()
		_ = m.Buckets()
	}
	close(stop)
	wg.Wait()
}

func TestErrKindNoSample(t *testing.T) {
	for _, k := range []ErrKind{ErrTimeout, ErrNetwork, ErrDial, ErrReset, ErrFD} {
		if !k.NoSample() {
			t.Errorf("%s should carry no latency sample", k)
		}
	}
	for _, k := range []ErrKind{ErrNone, ErrStatus, ErrCheck, ErrDropped} {
		if k.NoSample() {
			t.Errorf("%s should keep its sample semantics", k)
		}
	}
}

func TestVUsStampedPerSecond(t *testing.T) {
	m := NewStore()
	recordAt(m, 0, 5*time.Millisecond, ErrNone)
	m.VUs("a", 3)
	m.VUs("b", 2)
	m.VUs("a", 0)
	s := m.Snapshot()
	// The current second's point carries the peak (5), even after "a" went to 0.
	var last *Point
	for i := range s.Points {
		last = &s.Points[i]
	}
	if last == nil || last.VUs != 5 {
		t.Fatalf("last point VUs = %+v, want peak 5", last)
	}
	// Export/Merge keeps per-second VUs and adds them across workers.
	a, b := NewStore(), NewStore()
	a.VUs("s", 4)
	b.VUs("s", 6)
	merged := Merge(a.Export(), b.Export()).Snapshot()
	v := 0
	for _, p := range merged.Points {
		v += p.VUs
	}
	if v != 10 {
		t.Errorf("merged per-second VUs = %d, want 10", v)
	}
}
