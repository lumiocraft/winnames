package cluster

import (
	"testing"

	"github.com/lumiocraft/classload/internal/metrics"
)

func TestCoveredSecondsCountsFoldedSpans(t *testing.T) {
	pts := []metrics.PointExport{{Second: 0, Span: 60}, {Second: 60, Span: 60}, {Second: 120}, {Second: 121}}
	if got := coveredSeconds(pts); got != 122 {
		t.Fatalf("covered %d, want 122 (two folded minutes plus two live seconds)", got)
	}
	if got := coveredSeconds([]metrics.PointExport{{Second: 0}, {Second: 1}, {Second: 2}}); got != 3 {
		t.Fatalf("dense live points: %d, want 3", got)
	}
	if coveredSeconds(nil) != 0 {
		t.Fatal("no points should cover 0")
	}
}
