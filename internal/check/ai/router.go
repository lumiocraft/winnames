package ai

import (
	"context"
	"errors"
	"sync"
	"time"
)

// Router tries providers in order and skips any that is cooling down after a
// rate-limit or quota answer. When every provider is out it returns
// ErrAllExhausted and the caller uses the offline fallback.
type Router struct {
	mu        sync.Mutex
	providers []Provider
	until     map[string]time.Time // provider -> do not call before
	Now       func() time.Time
	Keys      []string // exact key values, used to redact errors
	// Log receives one redacted line per decision ("groq: cooling down 30s"). Optional.
	Log func(string)
}

// NewRouter keeps the given order: put the provider you trust most first.
func NewRouter(ps ...Provider) *Router {
	return &Router{providers: ps, until: map[string]time.Time{}, Now: time.Now}
}

// DefaultCooldown is used when a provider gives no Retry-After.
const DefaultCooldown = 30 * time.Second

// DailyCooldown is used for a daily quota with no reset time given: wait
// until the next check after this long.
const DailyCooldown = 6 * time.Hour

func (r *Router) logf(s string) {
	if r.Log != nil {
		r.Log(Redact(s, r.Keys...))
	}
}

// Complete returns the first successful answer.
func (r *Router) Complete(ctx context.Context, req Request) (Response, error) {
	for _, p := range r.providers {
		if err := ctx.Err(); err != nil {
			return Response{}, err
		}
		r.mu.Lock()
		wait := r.until[p.Name()]
		r.mu.Unlock()
		if now := r.Now(); now.Before(wait) {
			r.logf(p.Name() + ": cooling down, skipped")
			continue
		}
		resp, err := p.Complete(ctx, req)
		if err == nil {
			return resp, nil
		}
		var le *LimitError
		switch {
		case errors.As(err, &le):
			d := le.RetryAfter
			if d <= 0 {
				d = DefaultCooldown
				if le.Daily {
					d = DailyCooldown
				}
			}
			r.mu.Lock()
			r.until[p.Name()] = r.Now().Add(d)
			r.mu.Unlock()
			r.logf(p.Name() + ": limit reached, cooling down " + d.String())
		case errors.Is(err, ErrAuth):
			r.mu.Lock()
			r.until[p.Name()] = r.Now().Add(24 * time.Hour) // a bad key will not fix itself
			r.mu.Unlock()
			r.logf(p.Name() + ": key rejected, provider disabled for this run")
		default:
			r.mu.Lock()
			r.until[p.Name()] = r.Now().Add(DefaultCooldown)
			r.mu.Unlock()
			r.logf(p.Name() + ": " + err.Error())
		}
	}
	return Response{}, ErrAllExhausted
}
