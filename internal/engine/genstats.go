package engine

import (
	"fmt"
	"runtime"
)

// Generator self-monitoring: the load generator watches its own health so a
// saturated generator is visible in the dashboard and reports instead of
// silently producing a lower bound of the truth.
//
// Saturation rules (evaluated per tick, about once a second):
//   - CPU above 90% of all cores for 3 consecutive ticks
//   - open file descriptors at or above 90% of the soft limit
//   - the arrival scheduler fell behind (iterations dropped this interval)

// genSample is one reading of the process.
type genSample struct {
	cpuPct     float64 // percent of all cores; -1 when the platform cannot say
	rssMB      float64
	fds        int   // -1 when unknown
	fdSoft     int64 // soft open-file limit; 0 when unknown
	goroutines int
}

// readGenSample reads the live process. Tests stub it.
var readGenSample = realGenSample

type genState struct {
	cpuStreak int
}

// update folds one tick's reading plus the interval's dropped-iteration
// count into the Tick fields.
func (g *genState) update(droppedDelta int64) (cpu, rss float64, fds, goroutines int, saturated bool, reason string) {
	s := readGenSample()
	cpu, rss, fds, goroutines = s.cpuPct, s.rssMB, s.fds, s.goroutines
	if s.cpuPct > 90 {
		g.cpuStreak++
	} else {
		g.cpuStreak = 0
	}
	switch {
	case g.cpuStreak >= 3:
		saturated = true
		reason = fmt.Sprintf("generator CPU above 90%% for %ds - results are a lower bound; add workers or lower the rate", g.cpuStreak)
	case s.fdSoft > 0 && s.fds >= 0 && float64(s.fds) >= 0.9*float64(s.fdSoft):
		saturated = true
		reason = fmt.Sprintf("generator file descriptors at %d/%d - raise the ulimit or lower max_conns_per_host", s.fds, s.fdSoft)
	case droppedDelta > 0:
		saturated = true
		reason = fmt.Sprintf("arrival scheduler behind: %d iterations dropped this interval - lower the rate or raise vu_pool", droppedDelta)
	}
	return cpu, rss, fds, goroutines, saturated, reason
}

// runtimeSample is the part every platform can report.
func runtimeSample() genSample {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	return genSample{cpuPct: -1, rssMB: float64(ms.Sys) / (1 << 20), fds: -1, goroutines: runtime.NumGoroutine()}
}
