package spec

import (
	"math"
	"time"
)

// Plan is what a test would do at most, worked out from the file alone with
// no traffic sent. It feeds the safety caps and the dry-run printout.
type Plan struct {
	Scenarios []ScenarioPlan
	Duration  time.Duration // longest scenario end (start_after + length)
	PeakVUs   int           // sum over scenarios of peak VUs (open: the pool bound)
	PeakRate  float64       // iterations per second, summed over open scenarios
	// EstRequests is exact for open workloads (arrivals x steps). Closed
	// workloads depend on response time, so they are left out and Known is false.
	EstRequests float64
	Known       bool
}

// ScenarioPlan is the plan of one scenario.
type ScenarioPlan struct {
	Name        string
	Model       string
	Length      time.Duration
	StartAfter  time.Duration
	PeakVUs     int
	PeakRate    float64 // iterations per second
	Iterations  float64 // expected, open only
	Steps       int
	PeakReqRate float64 // PeakRate x steps, open only
}

// StagesLength is the sum of stage durations.
func StagesLength(w Workload) time.Duration {
	var d time.Duration
	for _, s := range w.Stages {
		d += s.Duration.D()
	}
	return d
}

// Estimate computes the plan.
func (t *Test) Estimate() Plan {
	p := Plan{Known: true}
	for _, sc := range t.Scenarios {
		w := sc.Workload
		sp := ScenarioPlan{Name: sc.Name, Model: w.Model, StartAfter: w.StartAfter.D(), Steps: len(sc.Steps)}
		sp.Length = w.Duration.D()
		if len(w.Stages) > 0 {
			sp.Length = StagesLength(w)
		}
		peak := float64(w.VUs)
		if w.Model == "open" {
			peak = w.Rate
		}
		for _, s := range w.Stages {
			peak = math.Max(peak, s.Target)
		}
		if w.Model == "open" {
			unit := w.TimeUnit.D()
			if unit <= 0 {
				unit = time.Second
			}
			sp.PeakRate = peak / unit.Seconds()
			prev := w.Rate
			var n float64
			if len(w.Stages) == 0 {
				n = w.Rate / unit.Seconds() * sp.Length.Seconds()
			}
			for _, s := range w.Stages {
				n += (prev + s.Target) / 2 / unit.Seconds() * s.Duration.D().Seconds()
				prev = s.Target
			}
			if w.Iterations > 0 && float64(w.Iterations) < n || (w.Iterations > 0 && sp.Length == 0) {
				n = float64(w.Iterations)
			}
			sp.Iterations = n
			sp.PeakReqRate = sp.PeakRate * float64(sp.Steps)
			sp.PeakVUs = w.VUPool
			if sp.PeakVUs == 0 {
				sp.PeakVUs = max(w.PreallocVUs, 100)
			}
			p.PeakRate += sp.PeakRate
			p.EstRequests += n * float64(sp.Steps)
		} else {
			sp.PeakVUs = int(peak)
			p.Known = false
		}
		p.PeakVUs += sp.PeakVUs
		if end := sp.StartAfter + sp.Length; end > p.Duration {
			p.Duration = end
		}
		p.Scenarios = append(p.Scenarios, sp)
	}
	return p
}
