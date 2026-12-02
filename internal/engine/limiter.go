package engine

import (
	"context"
	"sync"
	"time"
)

// limiter spaces requests so the run never exceeds the effective
// requests-per-second cap, whatever the workload model. It is a smooth
// schedule (one slot every 1/rps), not a burst bucket.
type limiter struct {
	mu       sync.Mutex
	interval time.Duration
	next     time.Time
}

func newLimiter(rps float64) *limiter {
	if rps <= 0 {
		return nil
	}
	return &limiter{interval: time.Duration(float64(time.Second) / rps)}
}

// wait blocks until the caller's slot; false means the context ended.
func (l *limiter) wait(ctx context.Context) bool {
	if l == nil {
		return true
	}
	l.mu.Lock()
	now := time.Now()
	if l.next.Before(now) {
		l.next = now
	}
	at := l.next
	l.next = l.next.Add(l.interval)
	l.mu.Unlock()
	d := time.Until(at)
	if d <= 0 {
		return ctx.Err() == nil
	}
	return sleep(ctx, d)
}
