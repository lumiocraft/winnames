package scenario

import (
	"fmt"
	"time"

	"github.com/lumiocraft/classload/internal/spec"
)

// ExpandPresets turns Workload.Profile into Workload.Stages. The peak is
// Workload.VUs (closed) or Workload.Rate (open) and the length is
// Workload.Duration:
//
//	soak        10% ramp up, 80% hold at peak, 10% ramp down
//	spike       30% at 10% of peak, 5% jump to peak, 15% hold, 5% drop back, 45% at 10%
//	stress      five equal steps at 20, 40, 60, 80 and 100% of peak, then a 10% ramp down
//	breakpoint  one linear ramp from 0 to 2x peak over the whole duration; pair it with
//	            an abort_on_fail threshold to stop at the knee
//
// After expansion Profile, Duration, VUs and Rate are cleared, the stages carry
// the whole plan. A scenario that already has stages is left alone, so the call
// is safe to repeat.
func ExpandPresets(t *spec.Test) error {
	for i := range t.Scenarios {
		w := &t.Scenarios[i].Workload
		name := t.Scenarios[i].Name
		if w.Profile == "" {
			continue
		}
		if len(w.Stages) > 0 {
			return fmt.Errorf("scenario %s: use either profile or stages, not both", name)
		}
		peak := float64(w.VUs)
		if w.Model == "open" {
			peak = w.Rate
		}
		d := w.Duration.D()
		if peak <= 0 || d <= 0 {
			return fmt.Errorf("scenario %s: profile %s needs a peak (vus for a closed workload, rate for an open one) and a duration", name, w.Profile)
		}
		frac := func(f float64) spec.Duration { return spec.Duration(time.Duration(float64(d) * f)) }
		st := func(f, target float64) spec.Stage { return spec.Stage{Duration: frac(f), Target: target} }
		switch w.Profile {
		case "soak":
			w.Stages = []spec.Stage{st(.1, peak), st(.8, peak), st(.1, 0)}
		case "spike":
			base := peak * .1
			w.Stages = []spec.Stage{st(.30, base), st(.05, peak), st(.15, peak), st(.05, base), st(.45, base)}
		case "stress":
			for k := 1; k <= 5; k++ {
				w.Stages = append(w.Stages, st(.18, peak*float64(k)/5))
			}
			w.Stages = append(w.Stages, st(.10, 0))
		case "breakpoint":
			stop := false
			for _, th := range t.Thresholds {
				if th.AbortOn && (th.Scenario == "" || th.Scenario == name) {
					stop = true
				}
			}
			if !stop {
				return fmt.Errorf("scenario %s: the breakpoint profile needs a threshold with abort_on_fail: true, that is what stops the ramp at the knee", name)
			}
			w.Stages = []spec.Stage{st(1, peak*2)}
		default:
			return fmt.Errorf("scenario %s: unknown profile %q (soak, spike, stress, breakpoint)", name, w.Profile)
		}
		w.Profile, w.Duration, w.VUs, w.Rate = "", 0, 0, 0
	}
	return nil
}

// StagesTotal is the summed stage duration.
func StagesTotal(st []spec.Stage) time.Duration {
	var d time.Duration
	for _, s := range st {
		d += s.Duration.D()
	}
	return d
}

// PeakTarget is the highest stage target, or the fixed VUs or Rate when there are no stages.
func PeakTarget(w spec.Workload) float64 {
	if len(w.Stages) == 0 {
		if w.Model == "open" {
			return w.Rate
		}
		return float64(w.VUs)
	}
	p := 0.0
	for _, s := range w.Stages {
		if s.Target > p {
			p = s.Target
		}
	}
	return p
}
