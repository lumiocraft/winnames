// Package mocks is a suite of local HTTP and WebSocket servers used to demo
// and test classload without ever touching a real site. Every server binds to
// the loopback interface only; there is no option to expose them.
package mock

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"net/http"
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

// SuiteOptions tunes the suite. The zero value is usable.
type SuiteOptions struct {
	Seed         uint64        // seeds every random decision; 0 means 1, so runs repeat
	SessionTTL   time.Duration // auth sessions, default 5 minutes
	RateLimit    float64       // /limited requests per second per key, default 50
	RateBurst    int           // token bucket size, default 10
	MaxDelay     time.Duration // upper bound for any artificial delay, default 30s
	ItemsSeeded  int           // rows in the REST store, default 100
	WindowLimit  int           // requests per window on /limited/window, default 20
	WindowLength time.Duration // default 1s
}

func (o SuiteOptions) withDefaults() SuiteOptions {
	if o.Seed == 0 {
		o.Seed = 1
	}
	if o.SessionTTL <= 0 {
		o.SessionTTL = 5 * time.Minute
	}
	if o.RateLimit <= 0 {
		o.RateLimit = 50
	}
	if o.RateBurst <= 0 {
		o.RateBurst = 10
	}
	if o.MaxDelay <= 0 {
		o.MaxDelay = 30 * time.Second
	}
	if o.ItemsSeeded <= 0 {
		o.ItemsSeeded = 100
	}
	if o.WindowLimit <= 0 {
		o.WindowLimit = 20
	}
	if o.WindowLength <= 0 {
		o.WindowLength = time.Second
	}
	return o
}

// Kind names one of the mock servers.
type Kind string

const (
	REST      Kind = "rest"
	Auth      Kind = "auth"
	Slow      Kind = "slow"
	Flaky     Kind = "flaky"
	WebSocket Kind = "ws"
	Limited   Kind = "limited"
)

// Kinds lists every mock in a stable order.
var Kinds = []Kind{REST, Auth, Slow, Flaky, WebSocket, Limited}

// Describe returns a one-line summary per kind, for help text.
func Describe(k Kind) string {
	switch k {
	case REST:
		return "CRUD /items with paging, ETag and 404/409/422 errors"
	case Auth:
		return "/login, cookie and bearer sessions, per-session /cart, expiry"
	case Slow:
		return "fixed, jittered and long-tail latency, chunked streams, hangs"
	case Flaky:
		return "random 5xx, every-Nth failure, dropped connections, truncated JSON"
	case WebSocket:
		return "echo, server ticker and slow-close over a hand-written RFC 6455"
	case Limited:
		return "token bucket and fixed window rate limits with 429 and Retry-After"
	}
	return ""
}

// Handler returns the handler for one kind. It is exported so a test can mount it
// on httptest without starting listeners.
func Handler(k Kind, o SuiteOptions) (http.Handler, error) {
	o = o.withDefaults()
	var mux *http.ServeMux
	switch k {
	case REST:
		mux = newREST(o)
	case Auth:
		mux = newAuth(o)
	case Slow:
		mux = newSlow(o)
	case Flaky:
		mux = newFlaky(o)
	case WebSocket:
		mux = newWS(o)
	case Limited:
		mux = newLimited(o)
	default:
		return nil, fmt.Errorf("unknown mock %q", k)
	}
	return withStats(string(k), mux), nil
}

// Combined mounts every mock on one handler under /<kind>/..., for demos that want
// a single port.
func Combined(o SuiteOptions) http.Handler {
	root := http.NewServeMux()
	for _, k := range Kinds {
		h, _ := Handler(k, o)
		root.Handle("/"+string(k)+"/", http.StripPrefix("/"+string(k), h))
	}
	root.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			writeJSON(w, 404, map[string]any{"error": "not found", "mounts": kindNames()})
			return
		}
		writeJSON(w, 200, map[string]any{"mocks": kindNames()})
	})
	return root
}

func kindNames() []string {
	out := make([]string, len(Kinds))
	for i, k := range Kinds {
		out[i] = string(k)
	}
	return out
}

// Suite is a set of running servers.
type Suite struct {
	mu      sync.Mutex
	servers map[Kind]*http.Server
	addrs   map[Kind]string
}

// Start launches the requested kinds (all when none are given) on random loopback
// ports. host must be a loopback address such as 127.0.0.1 or ::1.
func Start(host string, o SuiteOptions, kinds ...Kind) (*Suite, error) {
	if host == "" {
		host = "127.0.0.1"
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return nil, fmt.Errorf("mock servers only bind to loopback addresses, got %q", host)
	}
	if len(kinds) == 0 {
		kinds = Kinds
	}
	s := &Suite{servers: map[Kind]*http.Server{}, addrs: map[Kind]string{}}
	for _, k := range kinds {
		h, err := Handler(k, o)
		if err != nil {
			s.Close()
			return nil, err
		}
		ln, err := net.Listen("tcp", net.JoinHostPort(host, "0"))
		if err != nil {
			s.Close()
			return nil, err
		}
		srv := &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second}
		s.servers[k] = srv
		s.addrs[k] = ln.Addr().String()
		go func() { _ = srv.Serve(ln) }()
	}
	return s, nil
}

// URL returns the base URL of a running mock ("" if it was not started).
func (s *Suite) URL(k Kind) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if a, ok := s.addrs[k]; ok {
		return "http://" + a
	}
	return ""
}

// WSURL is URL with the ws scheme.
func (s *Suite) WSURL(k Kind) string {
	if u := s.URL(k); u != "" {
		return "ws" + u[len("http"):]
	}
	return ""
}

// Running lists the started kinds in stable order.
func (s *Suite) Running() []Kind {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Kind
	for _, k := range Kinds {
		if _, ok := s.servers[k]; ok {
			out = append(out, k)
		}
	}
	return out
}

// Close stops every server, dropping open connections.
func (s *Suite) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, srv := range s.servers {
		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		_ = srv.Shutdown(ctx)
		cancel()
		_ = srv.Close()
	}
	s.servers = map[Kind]*http.Server{}
}

// ---- shared helpers ----

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("content-type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func apiError(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]any{"error": msg})
}

// rng is a goroutine-safe seeded source.
type rng struct {
	mu sync.Mutex
	r  *rand.Rand
}

func newRNG(seed uint64) *rng { return &rng{r: rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))} }

func (g *rng) Float() float64 { g.mu.Lock(); defer g.mu.Unlock(); return g.r.Float64() }
func (g *rng) Intn(n int) int { g.mu.Lock(); defer g.mu.Unlock(); return g.r.IntN(n) }
func (g *rng) Norm() float64  { g.mu.Lock(); defer g.mu.Unlock(); return g.r.NormFloat64() }

// sleepCtx waits for d or until the request is cancelled. It reports whether the
// full delay elapsed.
func sleepCtx(r *http.Request, d time.Duration) bool {
	if d <= 0 {
		return true
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-r.Context().Done():
		return false
	}
}

func clampDur(d, max time.Duration) time.Duration {
	if d < 0 {
		return 0
	}
	if d > max {
		return max
	}
	return d
}

// ---- stats ----

type stats struct {
	name     string
	started  time.Time
	total    atomic.Int64
	inflight atomic.Int64
	mu       sync.Mutex
	byStatus map[int]int64
	byPath   map[string]int64
}

type statusWriter struct {
	http.ResponseWriter
	code int
}

func (w *statusWriter) WriteHeader(c int) {
	if w.code == 0 {
		w.code = c
	}
	w.ResponseWriter.WriteHeader(c)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.code == 0 {
		w.code = 200
	}
	return w.ResponseWriter.Write(b)
}

func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Hijack keeps WebSocket upgrades and dropped-connection mocks working through the wrapper.
func (w *statusWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	h, ok := w.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, errors.New("hijack not supported")
	}
	if w.code == 0 {
		w.code = 101
	}
	return h.Hijack()
}

func withStats(name string, next http.Handler) http.Handler {
	st := &stats{name: name, started: time.Now(), byStatus: map[int]int64{}, byPath: map[string]int64{}}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/__stats":
			st.mu.Lock()
			paths := make([]string, 0, len(st.byPath))
			for p := range st.byPath {
				paths = append(paths, p)
			}
			sort.Strings(paths)
			byPath := map[string]int64{}
			for _, p := range paths {
				byPath[p] = st.byPath[p]
			}
			byStatus := map[string]int64{}
			for c, n := range st.byStatus {
				byStatus[fmt.Sprint(c)] = n
			}
			st.mu.Unlock()
			writeJSON(w, 200, map[string]any{
				"mock": st.name, "uptime_s": time.Since(st.started).Seconds(),
				"requests": st.total.Load(), "in_flight": st.inflight.Load(),
				"by_status": byStatus, "by_path": byPath,
			})
			return
		case "/healthz":
			writeJSON(w, 200, map[string]any{"ok": true, "mock": st.name})
			return
		}
		st.total.Add(1)
		st.inflight.Add(1)
		sw := &statusWriter{ResponseWriter: w}
		defer func() {
			st.inflight.Add(-1)
			code := sw.code
			if code == 0 {
				code = 200
			}
			st.mu.Lock()
			st.byStatus[code]++
			if len(st.byPath) < 200 {
				st.byPath[r.Method+" "+r.URL.Path]++
			}
			st.mu.Unlock()
		}()
		next.ServeHTTP(sw, r)
	})
}
