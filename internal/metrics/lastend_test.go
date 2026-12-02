package metrics

import (
	"testing"
	"time"
)

func TestStoreTracksLastSampleEnd(t *testing.T) {
	m := NewStore()
	if !m.Snapshot().LastEnd.IsZero() {
		t.Fatal("no samples: LastEnd should be zero")
	}
	base := time.Now()
	m.Record(Sample{Scenario: "s", Step: "a", End: base.Add(2 * time.Second)})
	m.Record(Sample{Scenario: "s", Step: "a", End: base.Add(1 * time.Second)}) // earlier, out of order
	if le := m.Snapshot().LastEnd; !le.Equal(base.Add(2 * time.Second)) {
		t.Fatalf("LastEnd %v, want %v", le, base.Add(2*time.Second))
	}
}
