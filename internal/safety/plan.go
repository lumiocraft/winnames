package safety

import (
	"fmt"
	"math"
	"time"

	"github.com/lumiocraft/classload/internal/spec"
)

// checkWorkload refuses a test whose workload is above the effective caps and
// names the command line flag that would lift each cap. Caps can only come
// from the command line, never from the test file.
func checkWorkload(t *spec.Test, d *Decision) {
	c := d.Effective
	bad := func(format string, a ...any) { d.Problems = append(d.Problems, fmt.Sprintf(format, a...)) }
	for _, sc := range t.Scenarios {
		w := sc.Workload
		if w.VUs < 0 || w.Rate < 0 || w.Iterations < 0 || w.VUPool < 0 || w.PreallocVUs < 0 ||
			w.Duration < 0 || w.StartAfter < 0 || w.TimeUnit < 0 ||
			math.IsNaN(w.Rate) || math.IsInf(w.Rate, 0) {
			if w.Rate < 0 {
				bad("scenario %s: rate must be > 0 (got %g)", sc.Name, w.Rate)
			} else {
				bad("scenario %s: workload values must be finite and not negative", sc.Name)
			}
			continue
		}
		for _, s := range w.Stages {
			if s.Target < 0 || s.Duration < 0 || math.IsNaN(s.Target) || math.IsInf(s.Target, 0) {
				bad("scenario %s: stage values must be finite and not negative", sc.Name)
			}
		}
	}
	p := t.Estimate()
	for _, sp := range p.Scenarios {
		if sp.Model != "open" && sp.PeakVUs > c.MaxVUs {
			bad("scenario %s: %d VUs is above the cap of %d (lift it with --max-vus)", sp.Name, sp.PeakVUs, c.MaxVUs)
		}
		if sp.Model == "open" {
			if sp.PeakRate > c.MaxRate {
				bad("scenario %s: %.0f iterations/s is above the cap of %.0f (lift it with --max-rate)", sp.Name, sp.PeakRate, c.MaxRate)
			}
			if sp.PeakVUs > c.MaxVUs {
				bad("scenario %s: vu_pool %d is above the cap of %d (lift it with --max-vus)", sp.Name, sp.PeakVUs, c.MaxVUs)
			}
		}
		if end := sp.StartAfter + sp.Length; end > c.MaxRunTime {
			bad("scenario %s: runs until %v, above the cap of %v (lift it with --max-time)", sp.Name, end.Round(time.Second), c.MaxRunTime)
		}
	}
	var reqRate float64
	for _, sp := range p.Scenarios {
		reqRate += sp.PeakReqRate
	}
	if reqRate > c.MaxRPS {
		bad("peak %.0f requests/s is above the cap of %.0f (lift it with --max-rps)", reqRate, c.MaxRPS)
	}
	if p.PeakVUs > c.MaxVUs && len(t.Scenarios) > 1 {
		bad("all scenarios together peak at %d VUs, above the cap of %d (lift it with --max-vus)", p.PeakVUs, c.MaxVUs)
	}
}
