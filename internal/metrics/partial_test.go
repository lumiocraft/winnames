package metrics

// A trailing second with under half a second of traffic is flagged partial,
// and FullPoints drops it: a 100.005s run must not end its rps series with a
// point holding 5ms of traffic (the "rps = 2 after a 100s run" bug).

import (
	"testing"
	"time"
)

func TestTrailingPartialSecondFlagged(t *testing.T) {
	m := NewStore()
	for sec := 0; sec < 100; sec++ {
		for i := 0; i < 10; i++ {
			recordAt(m, time.Duration(sec)*time.Second+time.Duration(i)*time.Millisecond, 10*time.Millisecond, ErrNone)
		}
	}
	// The run ends 5ms into second 100: two samples land there.
	recordAt(m, 100*time.Second, 10*time.Millisecond, ErrNone)
	recordAt(m, 100*time.Second+5*time.Millisecond, 10*time.Millisecond, ErrNone)
	snap := m.Snapshot()
	last := snap.Points[len(snap.Points)-1]
	if !last.Partial {
		t.Fatal("the 5ms final second is not flagged partial")
	}
	if snap.Points[len(snap.Points)-2].Partial {
		t.Fatal("a full second must not be flagged partial")
	}
	full := snap.FullPoints()
	if len(full) != len(snap.Points)-1 {
		t.Fatalf("FullPoints %d, want one less than %d", len(full), len(snap.Points))
	}
}

func TestFullSecondNotPartial(t *testing.T) {
	m := NewStore()
	for i := 0; i < 10; i++ {
		recordAt(m, time.Duration(i)*time.Millisecond, time.Millisecond, ErrNone)
	}
	// A sample 1.5s later: second 0 closed with a full second of coverage.
	recordAt(m, 1500*time.Millisecond, time.Millisecond, ErrNone)
	snap := m.Snapshot()
	if snap.Points[0].Partial {
		t.Error("second 0 has a full second of samples behind it: not partial")
	}
}

func TestExportMergeCarriesLastEndAndPartial(t *testing.T) {
	m := NewStore()
	for sec := 0; sec < 3; sec++ {
		recordAt(m, time.Duration(sec)*time.Second, 10*time.Millisecond, ErrNone)
	}
	recordAt(m, 3*time.Second+5*time.Millisecond, 10*time.Millisecond, ErrNone) // 5ms into second 3
	e := m.Export()
	if e.LastEnd.IsZero() {
		t.Fatal("export lost LastEnd")
	}
	merged := Merge(e, e)
	if !merged.LastEnd.Equal(e.LastEnd) {
		t.Fatalf("merged LastEnd %v, want %v", merged.LastEnd, e.LastEnd)
	}
	snap := merged.Snapshot()
	last := snap.Points[len(snap.Points)-1]
	if !last.Partial {
		t.Error("merged snapshot: trailing 5ms second not flagged partial")
	}
}
