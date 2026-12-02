package metrics

// Memory retention: per-second histograms compact to sparse data after the
// live window, and fold into per-minute cells after retainSeconds, bounding
// memory on long soaks without changing short-run output.

import (
	"math/rand"
	"os"
	"runtime"
	"testing"
	"time"
)

func TestCompactKeepsPercentilesAndP999(t *testing.T) {
	m := NewStore()
	for i := 0; i < 100; i++ {
		recordAt(m, 100*time.Millisecond, time.Duration(10+i%90)*time.Millisecond, ErrNone)
	}
	before := m.Snapshot().Points[0]
	// A sample 10s in forces compaction of second 0.
	recordAt(m, 10*time.Second, 5*time.Millisecond, ErrNone)
	after := m.Snapshot().Points[0]
	for _, q := range [][2]int64{{before.P50Ns, after.P50Ns}, {before.P95Ns, after.P95Ns}, {before.P99Ns, after.P99Ns}, {before.P999Ns, after.P999Ns}, {before.SvcP95Ns, after.SvcP95Ns}} {
		if q[0] != q[1] {
			t.Errorf("percentile changed by compaction: %v -> %v", q[0], q[1])
		}
	}
	if len(m.psec) > 4 {
		t.Errorf("live histograms after compaction: %d, want <= 4", len(m.psec))
	}
	// The export path carries the compacted second as sparse data.
	e := m.Export()
	var pe *PointExport
	for i := range e.Points {
		if e.Points[i].Second == 0 {
			pe = &e.Points[i]
		}
	}
	if pe == nil || pe.Resp.Total() != 100 {
		t.Fatalf("exported compacted second: %+v", pe)
	}
	if pe.Resp.Dist().P95 != before.P95Ns {
		t.Errorf("exported p95 %v, want %v", pe.Resp.Dist().P95, before.P95Ns)
	}
}

func TestLateSampleMergesBackAfterCompaction(t *testing.T) {
	m := NewStore()
	for i := 0; i < 50; i++ {
		recordAt(m, 100*time.Millisecond, 10*time.Millisecond, ErrNone)
	}
	recordAt(m, 10*time.Second, 5*time.Millisecond, ErrNone)         // compacts second 0
	recordAt(m, 200*time.Millisecond, 500*time.Millisecond, ErrNone) // late: re-opens second 0
	recordAt(m, 20*time.Second, 5*time.Millisecond, ErrNone)         // compacts second 0 again, merging back
	p := m.Snapshot().Points[0]
	if p.Count != 51 {
		t.Errorf("count %d, want 51", p.Count)
	}
	if p.MaxNs < 500e6 {
		t.Errorf("max %v, want the late 500ms sample", time.Duration(p.MaxNs))
	}
	// p99 of 51 samples rounds down to the 50th (HDR semantics), so the late
	// sample shows at p99.9.
	if p.P999Ns < 400e6 {
		t.Errorf("p99.9 %v, want it to include the late 500ms sample", time.Duration(p.P999Ns))
	}
}

func TestCoarseFoldingBoundsMemory(t *testing.T) {
	m := NewStore()
	// 420 seconds of traffic: everything older than retainSeconds must fold.
	for sec := int64(0); sec < 420; sec++ {
		for i := 0; i < 10; i++ {
			recordAt(m, time.Duration(sec)*time.Second+time.Duration(i)*time.Millisecond,
				time.Duration(10+i)*time.Millisecond, ErrNone)
		}
	}
	if len(m.pcoarse) == 0 {
		t.Fatal("nothing folded after retainSeconds")
	}
	if len(m.points) > retainSeconds+4 {
		t.Errorf("per-second points: %d, want <= %d", len(m.points), retainSeconds+4)
	}
	if len(m.pdone) > retainSeconds+4 {
		t.Errorf("sparse seconds: %d, want <= %d", len(m.pdone), retainSeconds+4)
	}
	if len(m.sumNs) > retainSeconds+4 {
		t.Errorf("sum entries: %d, want <= %d", len(m.sumNs), retainSeconds+4)
	}
	// Totals survive folding: 4200 samples between live points and the raw
	// coarse cells (snapshot coarse points are per-second rates, see below).
	total := int64(0)
	for _, p := range m.Snapshot().Points {
		total += p.Count
	}
	for _, c := range m.pcoarse {
		total += c.count - (c.count+coarseSpan/2)/coarseSpan // raw minus the per-second value the snapshot shows
	}
	if total != 4200 {
		t.Errorf("snapshot point counts: %d, want 4200", total)
	}
	// A folded cell carries per-second values: 10 rps of traffic must read as
	// Count 10, not the 600 requests of its 60s span (unit mix: the Peak RPS
	// KPI showed 60x too much).
	for _, k := range m.coarseKeys() {
		p := m.coarsePoint(k, m.pcoarse[k])
		if p.Count != 10 {
			t.Errorf("coarse point %d: Count %d, want the per-second rate 10", k, p.Count)
		}
		if p.MaxNs < 19e6 {
			t.Errorf("coarse point %d: MaxNs %v, per-request values stay raw", k, p.MaxNs)
		}
	}
	var etotal int64
	for _, p := range m.Export().Points {
		etotal += p.Count
	}
	if etotal != 4200 {
		t.Errorf("export point counts: %d, want 4200", etotal)
	}
}

func TestShortRunUnchanged(t *testing.T) {
	m := NewStore()
	for sec := int64(0); sec < 30; sec++ {
		recordAt(m, time.Duration(sec)*time.Second, 10*time.Millisecond, ErrNone)
	}
	if len(m.pcoarse) != 0 {
		t.Error("a run under retainSeconds must not fold anything")
	}
	if n := len(m.Snapshot().Points); n != 30 {
		t.Errorf("points %d, want 30 one-second points", n)
	}
}

// TestSoakMemory measures real heap growth over a simulated 10-minute soak at
// 1000 samples/s. Skip by default; run with CLASSLOAD_MEMTEST=1.
func TestSoakMemory(t *testing.T) {
	if os.Getenv("CLASSLOAD_MEMTEST") != "1" {
		t.Skip("set CLASSLOAD_MEMTEST=1 to measure")
	}
	m := NewStore()
	rng := rand.New(rand.NewSource(1))
	var mem runtime.MemStats
	recorded := func(sec int64) {
		for i := 0; i < 1000; i++ {
			recordAt(m, time.Duration(sec)*time.Second+time.Duration(i)*time.Microsecond,
				time.Duration(5+rng.Intn(200))*time.Millisecond, ErrNone)
		}
	}
	for sec := int64(0); sec < 10; sec++ {
		recorded(sec) // warm up: live window + first compactions
	}
	runtime.GC()
	runtime.ReadMemStats(&mem)
	base := mem.HeapAlloc
	for sec := int64(10); sec < 600; sec++ {
		recorded(sec)
	}
	runtime.GC()
	runtime.ReadMemStats(&mem)
	grew := int64(mem.HeapAlloc) - int64(base)
	perSec := grew / 590
	t.Logf("heap after 590 more seconds: grew %.1f KB total, %.1f KB/s", float64(grew)/1024, float64(perSec)/1024)
	if perSec > 20*1024 {
		t.Errorf("growth %.1f KB/s, want under 20 KB/s", float64(perSec)/1024)
	}
}

// A merged (cluster) export must read as per-second values too: folded cells
// carry their span, so 10 rps over three workers reads as 30, not 1800.
func TestMergedExportSnapshotIsPerSecond(t *testing.T) {
	var parts []Export
	for w := 0; w < 3; w++ {
		m := NewStore()
		for sec := int64(0); sec < 420; sec++ {
			for i := 0; i < 10; i++ {
				recordAt(m, time.Duration(sec)*time.Second+time.Duration(i)*time.Millisecond,
					time.Duration(10+i)*time.Millisecond, ErrNone)
			}
		}
		parts = append(parts, m.Export())
	}
	merged := Merge(parts...)
	folded := 0
	for _, p := range merged.Points {
		if p.Span > 1 {
			folded++
		}
	}
	if folded == 0 {
		t.Fatal("no folded cells in the merged export")
	}
	var total int64
	for _, p := range merged.Snapshot().Points {
		if p.Count != 30 {
			t.Errorf("point at %v: Count %d, want the per-second rate 30", p.T.Sub(merged.Started), p.Count)
		}
		total += p.Count
	}
	// Raw totals still add up (3 workers x 4200).
	var raw int64
	for _, p := range merged.Points {
		raw += p.Count
	}
	if raw != 12600 {
		t.Errorf("raw merged counts %d, want 12600", raw)
	}
	_ = total
}

// A worker cannot stretch a folded cell: Span is clamped to the real fold
// width in Merge, so a hostile or buggy export cannot zero out the series.
func TestMergeClampsSpan(t *testing.T) {
	huge := Export{Points: []PointExport{{Second: 0, Span: 1 << 40, Count: 600}}}
	neg := Export{Points: []PointExport{{Second: 60, Span: -5, Count: 7}}}
	m := Merge(huge, neg)
	byS := map[int64]PointExport{}
	for _, p := range m.Points {
		byS[p.Second] = p
	}
	if byS[0].Span != coarseSpan {
		t.Errorf("huge span merged as %d, want %d", byS[0].Span, coarseSpan)
	}
	if byS[60].Span != 0 {
		t.Errorf("negative span merged as %d, want 0", byS[60].Span)
	}
	if got := m.Snapshot().Points[0].Count; got != 10 {
		t.Errorf("per-second value %d, want 10 (600 over a 60s cell)", got)
	}
}
