package report

// A run that ends 5ms into its last second must not draw that second as a
// full-width dip in the rps series or count it toward the peak.

import (
	"testing"
	"time"

	"github.com/lumiocraft/classload/internal/metrics"
)

func TestBuildDropsTrailingPartialSecond(t *testing.T) {
	t0, r := fixture()
	snap := r.Snapshot
	snap.Points = append(snap.Points, metrics.Point{T: snap.Started.Add(3 * time.Second), Count: 2, VUs: 30, Partial: true})
	r.Snapshot = snap
	doc, err := Build(t0, r)
	if err != nil {
		t.Fatal(err)
	}
	if len(doc.RPS) != 3 || doc.RPS[2] != 70 {
		t.Errorf("rps series = %v, want the 3 full seconds", doc.RPS)
	}
	for _, k := range doc.KPIs {
		if k.Label == "Peak RPS" && k.Value != "70" {
			t.Errorf("peak rps = %s, want 70 (the 2 rps partial second is not a peak anyway, but the dip must not shorten the series)", k.Value)
		}
	}
	if len(doc.Latency.Labels) != 3 {
		t.Errorf("latency series = %d points, want 3 full seconds", len(doc.Latency.Labels))
	}
}
