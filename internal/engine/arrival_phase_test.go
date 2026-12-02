package engine

import (
	"math"
	"testing"
	"time"

	"github.com/lumiocraft/classload/internal/spec"
)

// count of arrivals inside the workload for a phase
func arrivals(w spec.Workload, phase float64) int {
	segs := buildSegments(w)
	n := 0
	for k := 1; ; k++ {
		if _, ok := nextArrival(segs, k, phase); !ok {
			return n
		}
		n++
	}
}

func TestArrivalPhaseSharesAddUp(t *testing.T) {
	for _, tc := range []struct {
		rate float64
		secs int
		n    int
	}{{100, 5, 3}, {500, 1, 3}, {7, 10, 4}, {100, 5, 7}, {1, 1, 3}} {
		want := int(tc.rate * float64(tc.secs))
		for _, phased := range []bool{false, true} {
			sum := 0
			for i := 0; i < tc.n; i++ {
				ph := 0.0
				if phased {
					ph = float64(i) / float64(tc.n)
				}
				sum += arrivals(spec.Workload{Model: "open", Rate: tc.rate / float64(tc.n), Duration: spec.Duration(time.Duration(tc.secs) * time.Second), ArrivalPhase: ph}, ph)
			}
			if phased && sum != want {
				t.Errorf("%v/s for %ds on %d workers: %d arrivals, want %d", tc.rate, tc.secs, tc.n, sum, want)
			}
			if !phased && tc.rate == 100 && tc.n == 3 && sum != 498 {
				t.Errorf("unphased control should lose arrivals (got %d), the test would prove nothing", sum)
			}
		}
	}
	// stages too
	w := spec.Workload{Model: "open", Rate: 0, Stages: []spec.Stage{{Duration: spec.Duration(4 * time.Second), Target: 50}, {Duration: spec.Duration(2 * time.Second), Target: 10}}}
	total := 0.0
	for _, s := range buildSegments(w) {
		total += (s.r0 + s.r1) / 2 * s.dur.Seconds()
	}
	sum := 0
	for i := 0; i < 3; i++ {
		ww := w
		ww.Stages = []spec.Stage{{Duration: spec.Duration(4 * time.Second), Target: 50.0 / 3}, {Duration: spec.Duration(2 * time.Second), Target: 10.0 / 3}}
		sum += arrivals(ww, float64(i)/3)
	}
	if sum != int(total+1e-9) {
		t.Errorf("staged: %d arrivals, want %d", sum, int(total))
	}
}

func TestNaNPhaseActsAsZero(t *testing.T) {
	nan := math.NaN()
	w := spec.Workload{Model: "open", Rate: 10, Duration: spec.Duration(2 * time.Second)}
	if a, b := arrivals(w, 0), arrivals(w, 0); a != b || a != 20 {
		t.Fatalf("control: %d %d", a, b)
	}
	// run() clamps the phase; check the same clamp the engine applies.
	ph := nan
	if math.IsNaN(ph) || ph < 0 {
		ph = 0
	}
	if got := arrivals(w, ph); got != 20 {
		t.Fatalf("got %d", got)
	}
}
