package cluster

import (
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	"github.com/lumiocraft/classload/internal/spec"
)

// Reserved Vars keys. A feeder with the queue strategy reads them to take
// every Count-th row starting at Index, so workers never reuse a row.
const (
	VarWorkerIndex = "_worker_index"
	VarWorkerCount = "_worker_count"
)

// Apportion splits total into n whole parts that add up to total; the first
// total%n parts get one extra.
func Apportion(total, n int) []int {
	out := make([]int, n)
	if n == 0 {
		return out
	}
	for i := range out {
		out[i] = total / n
		if i < total%n {
			out[i]++
		}
	}
	return out
}

func part(total, i, n int) int { return Apportion(total, n)[i] }

// SplitChecked returns worker i's (0-based) share of t out of n workers: user
// counts are shared out exactly, arrival rates are divided, thresholds are
// removed (the coordinator judges them on the merged data). It refuses plans
// it cannot divide honestly.
func SplitChecked(t *spec.Test, i, n int) (*spec.Test, error) {
	if n < 1 || i < 0 || i >= n {
		return nil, fmt.Errorf("worker %d of %d does not exist", i, n)
	}
	b, err := json.Marshal(t)
	if err != nil {
		return nil, err
	}
	var c spec.Test
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, err
	}
	c.Thresholds = nil
	if c.Vars == nil {
		c.Vars = map[string]string{}
	}
	c.Vars[VarWorkerIndex] = strconv.Itoa(i)
	c.Vars[VarWorkerCount] = strconv.Itoa(n)
	for si := range c.Scenarios {
		sc := &c.Scenarios[si]
		w := &sc.Workload
		if w.Profile != "" && len(w.Stages) == 0 {
			return nil, fmt.Errorf("scenario %q uses the %q profile: expand it into stages before splitting across workers", sc.Name, w.Profile)
		}
		if w.Iterations > 0 && !w.PerVU {
			if w.Iterations < n {
				return nil, fmt.Errorf("scenario %q has %d iterations for %d workers", sc.Name, w.Iterations, n)
			}
			w.Iterations = part(w.Iterations, i, n)
		}
		switch w.Model {
		case "closed", "":
			if w.VUs > 0 && w.VUs < n {
				return nil, fmt.Errorf("scenario %q has %d virtual users for %d workers: give every worker at least one, or use fewer workers", sc.Name, w.VUs, n)
			}
			w.VUs = part(w.VUs, i, n)
			for k := range w.Stages {
				if int(w.Stages[k].Target) > 0 && int(w.Stages[k].Target) < n {
					return nil, fmt.Errorf("scenario %q stage %d targets %v users for %d workers", sc.Name, k+1, w.Stages[k].Target, n)
				}
				w.Stages[k].Target = float64(part(int(w.Stages[k].Target), i, n))
			}
		case "open":
			w.Rate /= float64(n)
			w.ArrivalPhase = float64(i) / float64(n)
			for k := range w.Stages {
				w.Stages[k].Target /= float64(n)
			}
			w.PreallocVUs = part(w.PreallocVUs, i, n)
			if w.VUPool > 0 {
				w.VUPool = max(part(w.VUPool, i, n), 1)
			}
		default:
			return nil, fmt.Errorf("scenario %q: unknown workload model %q", sc.Name, w.Model)
		}
	}
	return &c, nil
}

// Split is SplitChecked for callers that already validated the plan; it
// returns the test unchanged if the plan cannot be split.
func Split(t *spec.Test, i, n int) *spec.Test {
	s, err := SplitChecked(t, i, n)
	if err != nil {
		return t
	}
	return s
}

// PlanFigures are the numbers the caps are judged against (from spec.Test.Estimate).
type PlanFigures struct {
	PeakVUs  int
	PeakRate float64 // iterations per second, open scenarios
	PeakRPS  float64 // requests per second, open scenarios
	RunTime  time.Duration
	Unknown  bool // a scenario has no length: only caps on VUs and rate apply
}

// Figures estimates the load a test asks for. Scenarios run at the same time.
func Figures(t *spec.Test) PlanFigures {
	p := t.Estimate()
	f := PlanFigures{PeakVUs: p.PeakVUs, PeakRate: p.PeakRate, RunTime: p.Duration}
	for i, sp := range p.Scenarios {
		f.PeakRPS += sp.PeakReqRate
		w := t.Scenarios[i].Workload
		if sp.Length <= 0 && w.Iterations <= 0 {
			f.Unknown = true
		}
	}
	return f
}
