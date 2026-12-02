package scenario

import (
	"math"
	"math/rand"
	"time"

	"github.com/lumiocraft/classload/internal/spec"
)

// ThinkKinds are the accepted values of spec.Think.Kind. An empty kind means none.
var ThinkKinds = []string{"none", "fixed", "uniform", "normal", "exponential"}

// ThinkDuration draws one pause.
//
//	none         0
//	fixed        Mean, or Min when Mean is not set
//	uniform      between Min and Max
//	normal       Mean +/- Stddev, clamped to [Min, Max] when those are set, never below 0
//	exponential  mean Mean, capped at Max when Max is set
func ThinkDuration(t spec.Think, r *rand.Rand) time.Duration {
	f := rand.Float64
	nf := rand.NormFloat64
	ef := rand.ExpFloat64
	if r != nil {
		f, nf, ef = r.Float64, r.NormFloat64, r.ExpFloat64
	}
	mean, lo, hi, sd := t.Mean.D(), t.Min.D(), t.Max.D(), t.Stddev.D()
	var d time.Duration
	switch t.Kind {
	case "fixed":
		d = mean
		if d == 0 {
			d = lo
		}
	case "uniform":
		if hi > lo {
			d = lo + time.Duration(f()*float64(hi-lo))
		} else {
			d = lo
		}
	case "normal":
		d = mean + time.Duration(nf()*float64(sd))
		if lo > 0 && d < lo {
			d = lo
		}
		if hi > 0 && d > hi {
			d = hi
		}
	case "exponential":
		d = time.Duration(ef() * float64(mean))
		if hi > 0 && d > hi {
			d = hi
		}
	}
	if d < 0 || math.IsNaN(float64(d)) {
		d = 0
	}
	return d
}
