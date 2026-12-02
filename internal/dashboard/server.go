package dashboard

import (
	"bytes"
	"context"
	"crypto/subtle"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

//go:embed index.html
var assets embed.FS

// Srv is the dashboard server. Create it with New.
type Srv struct {
	// Token, when set, is required on every request (Authorization: Bearer T,
	// the cl_token cookie, or ?token=T once, which sets the cookie). It is
	// mandatory when the server listens on a non-loopback address.
	Token string
	ctl   Controller
	mu    sync.Mutex
	subs  map[chan []byte]struct{}
	last  []byte
	// hist is the recent event stream, replayed to clients that connect
	// mid-run so their charts render immediately instead of staying empty
	// until the next tick. A new run starts it over.
	hist      [][]byte
	lastState string
	hosts     map[string]bool // extra Host names allowed when bound off loopback
}

// histCap bounds the replayed event stream (one tick per second: an hour).
const histCap = 3600

var _ Server = (*Srv)(nil)

// New returns a dashboard server that starts and stops runs through ctl.
func New(ctl Controller) *Srv {
	return &Srv{ctl: ctl, subs: map[chan []byte]struct{}{}, hosts: map[string]bool{}}
}

// Publish sends e to every SSE client. A slow client drops events, it never blocks the engine.
func (s *Srv) Publish(e Event) {
	b, err := json.Marshal(e)
	if err != nil {
		return
	}
	s.mu.Lock()
	if e.State == "running" && s.lastState != "running" {
		s.hist = s.hist[:0] // a new run's charts start empty
	}
	s.lastState = e.State
	s.last = b
	s.hist = append(s.hist, b)
	if len(s.hist) > histCap {
		s.hist = append([][]byte(nil), s.hist[len(s.hist)-histCap:]...)
	}
	for c := range s.subs {
		select {
		case c <- b:
		default:
		}
	}
	s.mu.Unlock()
}

// subscribe registers a client and returns it with the recent history under
// one lock, so a replayed stream and the live channel never overlap or gap.
func (s *Srv) subscribe() (chan []byte, [][]byte, func()) {
	c := make(chan []byte, 16)
	s.mu.Lock()
	s.subs[c] = struct{}{}
	hist := append([][]byte(nil), s.hist...)
	s.mu.Unlock()
	return c, hist, func() { s.mu.Lock(); delete(s.subs, c); s.mu.Unlock() }
}

// ListenAndServe serves until ctx is cancelled. Any bind address that is not
// loopback prints a warning, because POST /api/run sends traffic.
func (s *Srv) ListenAndServe(ctx context.Context, addr string) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return err
	}
	if !IsLocalHost(host) && s.Token == "" {
		return fmt.Errorf("listening on %s needs an access token: anyone who can reach it could start runs. Use --token (or CLASSLOAD_TOKEN), or listen on 127.0.0.1", addr)
	}
	if !IsLocalHost(host) {
		fmt.Fprintf(os.Stderr, "warning: dashboard listens on %s. Anyone who can reach it can start runs.\n", addr)
		if host != "" && host != "0.0.0.0" && host != "::" {
			s.hosts[strings.ToLower(host)] = true
		}
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: s.withAuth(s.Handler()), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		sc, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		srv.Shutdown(sc)
	}()
	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// Handler returns the routes. Exposed for tests and for embedding.
func (s *Srv) Handler() http.Handler {
	mux := http.NewServeMux()
	index, _ := assets.ReadFile("index.html")
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(index)
	})
	mux.HandleFunc("/favicon.ico", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) })
	mux.HandleFunc("/api/state", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		last := s.last
		s.mu.Unlock()
		if last == nil {
			last = []byte(`{"state":"idle"}`)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write(last)
	})
	mux.HandleFunc("/api/result", func(w http.ResponseWriter, r *http.Request) {
		b, ok := s.ctl.Result()
		if !ok {
			writeJSON(w, 404, map[string]string{"error": "no finished run yet"})
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Disposition", `inline; filename="classload-run.json"`)
		w.Write(b)
	})
	mux.HandleFunc("/events", func(w http.ResponseWriter, r *http.Request) {
		fl, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "streaming unsupported", 500)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		c, hist, done := s.subscribe()
		defer done()
		switch {
		case len(hist) > 1:
			// one envelope the client replays as if it had been connected all along
			fmt.Fprintf(w, "data: {\"replay\":[%s]}\n\n", bytes.Join(hist, []byte(",")))
		case len(hist) == 1:
			fmt.Fprintf(w, "data: %s\n\n", hist[0])
		}
		fl.Flush()
		ka := time.NewTicker(15 * time.Second)
		defer ka.Stop()
		for {
			select {
			case <-r.Context().Done():
				return
			case b := <-c:
				fmt.Fprintf(w, "data: %s\n\n", b)
				fl.Flush()
			case <-ka.C:
				fmt.Fprint(w, ": keep-alive\n\n")
				fl.Flush()
			}
		}
	})
	mux.HandleFunc("/api/run", func(w http.ResponseWriter, r *http.Request) {
		var req RunRequest
		if err := readJSON(w, r, &req, true); err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
		if err := s.ctl.Start(r.Context(), req); err != nil {
			writeJSON(w, statusFor(err), map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]string{"state": "running"})
	})
	mux.HandleFunc("/api/adjust", func(w http.ResponseWriter, r *http.Request) {
		adj, ok := s.ctl.(Adjuster)
		if !ok {
			writeJSON(w, http.StatusNotImplemented, map[string]string{"error": "live adjust is not supported by this engine"})
			return
		}
		var v struct {
			VUs int `json:"vus"`
		}
		if err := readJSON(w, r, &v, false); err != nil || v.VUs < 1 {
			writeJSON(w, 400, map[string]string{"error": "body must be {\"vus\": N} with N >= 1"})
			return
		}
		if err := adj.Adjust(v.VUs); err != nil {
			writeJSON(w, statusFor(err), map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]int{"vus": v.VUs})
	})
	mux.HandleFunc("/api/stop", func(w http.ResponseWriter, r *http.Request) {
		var v map[string]any
		if err := readJSON(w, r, &v, true); err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
		if err := s.ctl.Stop(); err != nil {
			writeJSON(w, statusFor(err), map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]string{"state": "stopping"})
	})
	return s.guard(mux)
}

func statusFor(err error) int {
	switch {
	case errors.Is(err, ErrBusy), errors.Is(err, ErrNoRun):
		return http.StatusConflict
	case errors.Is(err, ErrRefused):
		return http.StatusForbidden
	case errors.Is(err, ErrInvalid):
		return http.StatusUnprocessableEntity
	}
	return http.StatusInternalServerError
}

// IsLocalHost reports whether host is a loopback name or address.
func IsLocalHost(host string) bool {
	host = strings.Trim(host, "[]")
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// guard checks Host (DNS-rebinding), Origin and content type on writes.
func (s *Srv) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := r.Host
		if hh, _, err := net.SplitHostPort(host); err == nil {
			host = hh
		}
		if !IsLocalHost(host) && !s.hosts[strings.ToLower(strings.Trim(host, "[]"))] {
			http.Error(w, "forbidden host", http.StatusForbidden)
			return
		}
		switch r.Method {
		case http.MethodGet:
		case http.MethodPost:
			if o := r.Header.Get("Origin"); o != "" {
				ou, err := url.Parse(o)
				if err != nil || ou.Host != r.Host {
					http.Error(w, "forbidden origin", http.StatusForbidden)
					return
				}
			}
			if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
				http.Error(w, "json required", http.StatusUnsupportedMediaType)
				return
			}
		default:
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self' 'unsafe-inline'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
		next.ServeHTTP(w, r)
	})
}

func readJSON(w http.ResponseWriter, r *http.Request, v any, allowEmpty bool) error {
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		return err
	}
	if len(strings.TrimSpace(string(b))) == 0 && allowEmpty {
		return nil
	}
	return json.Unmarshal(b, v)
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

// withAuth enforces Token when one is set.
func (s *Srv) withAuth(next http.Handler) http.Handler {
	if s.Token == "" {
		return next
	}
	want := []byte(s.Token)
	ok := func(v string) bool { return subtle.ConstantTimeCompare([]byte(v), want) == 1 }
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if ok(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")) {
			next.ServeHTTP(w, r)
			return
		}
		if c, err := r.Cookie("cl_token"); err == nil && ok(c.Value) {
			next.ServeHTTP(w, r)
			return
		}
		if q := r.URL.Query().Get("token"); q != "" && ok(q) {
			http.SetCookie(w, &http.Cookie{Name: "cl_token", Value: q, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode})
			http.Redirect(w, r, r.URL.Path, http.StatusSeeOther)
			return
		}
		time.Sleep(200 * time.Millisecond)
		http.Error(w, "access token required", http.StatusUnauthorized)
	})
}
