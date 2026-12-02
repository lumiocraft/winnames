package mock

import (
	"math"
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"
)

type bucket struct {
	tokens float64
	last   time.Time
}

type window struct {
	start time.Time
	count int
}

func limiterKey(r *http.Request) string {
	if k := r.Header.Get("x-api-key"); k != "" {
		return "key:" + k
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	return "ip:" + host
}

func newLimited(o SuiteOptions) *http.ServeMux {
	var mu sync.Mutex
	buckets := map[string]*bucket{}
	windows := map[string]*window{}
	mux := http.NewServeMux()

	setLimitHeaders := func(w http.ResponseWriter, limit int, remaining float64, reset time.Duration) {
		w.Header().Set("x-ratelimit-limit", strconv.Itoa(limit))
		w.Header().Set("x-ratelimit-remaining", strconv.Itoa(int(math.Max(0, math.Floor(remaining)))))
		w.Header().Set("x-ratelimit-reset", strconv.FormatInt(int64(math.Ceil(reset.Seconds())), 10))
	}

	// /limited  token bucket per API key (x-api-key) or client IP
	mux.HandleFunc("GET /limited", func(w http.ResponseWriter, r *http.Request) {
		key := limiterKey(r)
		now := time.Now()
		mu.Lock()
		b := buckets[key]
		if b == nil {
			b = &bucket{tokens: float64(o.RateBurst), last: now}
			buckets[key] = b
		}
		b.tokens = math.Min(float64(o.RateBurst), b.tokens+now.Sub(b.last).Seconds()*o.RateLimit)
		b.last = now
		ok := b.tokens >= 1
		if ok {
			b.tokens--
		}
		remaining := b.tokens
		wait := time.Duration((1 - b.tokens) / o.RateLimit * float64(time.Second))
		mu.Unlock()
		setLimitHeaders(w, o.RateBurst, remaining, wait)
		if !ok {
			secs := int(math.Ceil(wait.Seconds()))
			if secs < 1 {
				secs = 1
			}
			w.Header().Set("retry-after", strconv.Itoa(secs))
			apiError(w, 429, "rate limit exceeded")
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "key": key})
	})

	// /limited/window  fixed window: WindowLimit requests per WindowLength per key
	mux.HandleFunc("GET /limited/window", func(w http.ResponseWriter, r *http.Request) {
		key := limiterKey(r)
		now := time.Now()
		mu.Lock()
		win := windows[key]
		if win == nil || now.Sub(win.start) >= o.WindowLength {
			win = &window{start: now}
			windows[key] = win
		}
		win.count++
		count := win.count
		reset := o.WindowLength - now.Sub(win.start)
		mu.Unlock()
		setLimitHeaders(w, o.WindowLimit, float64(o.WindowLimit-count), reset)
		if count > o.WindowLimit {
			secs := int(math.Ceil(reset.Seconds()))
			if secs < 1 {
				secs = 1
			}
			w.Header().Set("retry-after", strconv.Itoa(secs))
			apiError(w, 429, "window limit exceeded")
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "count": count})
	})

	mux.HandleFunc("POST /__reset", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		buckets = map[string]*bucket{}
		windows = map[string]*window{}
		mu.Unlock()
		writeJSON(w, 200, map[string]any{"reset": true})
	})
	return mux
}
