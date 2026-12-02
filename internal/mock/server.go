package mock

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Serve listens on addr until ctx ends. An addr with no host (":8080") binds to
// 127.0.0.1; any other host must be written out on purpose.
//
// Routes: / /login /register /grades /echo /slow /status/{code} /ws, shaped by
// Options (latency, jitter, error rate, rate limit, slow body). The richer
// per-feature mocks (rest, auth, slow, flaky, ws, limited) are mounted under
// /m/<name>/ and ignore Options; see Describe.
func Serve(ctx context.Context, addr string, o Options) error {
	ln, err := Listen(addr)
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: Handler0(o), ReadHeaderTimeout: 10 * time.Second}
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(ln) }()
	select {
	case <-ctx.Done():
		sctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
		_ = srv.Close()
		return nil
	case err := <-errc:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
}

// Listen opens the listener Serve uses, so a caller can read the chosen port
// (for example addr "127.0.0.1:0") before serving with ServeListener.
func Listen(addr string) (net.Listener, error) {
	if addr == "" {
		addr = "127.0.0.1:0"
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	if host == "" {
		host = "127.0.0.1"
	}
	return net.Listen("tcp", net.JoinHostPort(host, port))
}

// ServeListener is Serve on an already open listener.
func ServeListener(ctx context.Context, ln net.Listener, o Options) error {
	srv := &http.Server{Handler: Handler0(o), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
		_ = srv.Close()
	}()
	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// Handler0 builds the handler Serve uses (exported for httptest).
func Handler0(o Options) http.Handler {
	so := SuiteOptions{}.withDefaults()
	root := http.NewServeMux()
	auth := newAuth(so)
	g := newRNG(1)
	ws, _ := Handler(WebSocket, so)

	root.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{
			"service": "classload mock",
			"routes":  []string{"/login", "/register", "/me", "/logout", "/grades", "/cart", "/search", "/upload", "/health", "/echo", "/slow", "/status/{code}", "/flaky", "/ws", "/__stats", "/m/<name>/..."},
			"mocks":   kindNames(),
		})
	})
	root.Handle("POST /login", auth)
	root.Handle("POST /register", auth)
	root.Handle("GET /grades", auth)
	root.Handle("GET /me", auth)
	root.Handle("POST /logout", auth)
	root.Handle("GET /cart", auth)
	root.Handle("POST /cart/add", auth)
	root.Handle("DELETE /cart", auth)
	root.HandleFunc("GET /search", searchHandler)
	root.HandleFunc("POST /upload", uploadHandler(o.MaxUploadBytes))
	root.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{"status": "ok"})
	})

	root.HandleFunc("/echo", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		hdr := map[string]string{}
		for k, v := range r.Header {
			lk := strings.ToLower(k)
			if lk == "authorization" || lk == "cookie" || lk == "x-api-key" {
				hdr[lk] = "[redacted]"
				continue
			}
			hdr[lk] = strings.Join(v, ",")
		}
		out := map[string]any{"method": r.Method, "path": r.URL.Path, "query": r.URL.Query(), "headers": hdr, "bytes": len(body), "body": string(body)}
		var parsed any
		if len(body) > 0 && json.Unmarshal(body, &parsed) == nil {
			out["json"] = parsed // a JSON body is also reflected as a value
		}
		writeJSON(w, 200, out)
	})

	root.HandleFunc("GET /slow", func(w http.ResponseWriter, r *http.Request) {
		chunks, _ := strconv.Atoi(r.URL.Query().Get("chunks"))
		if chunks < 1 || chunks > 1000 {
			chunks = 10
		}
		gap := o.SlowBodyChunk
		if gap <= 0 {
			gap = 50 * time.Millisecond
		}
		w.Header().Set("content-type", "text/plain")
		fl, _ := w.(http.Flusher)
		for i := 1; i <= chunks; i++ {
			if !sleepCtx(r, gap) {
				return
			}
			_, _ = w.Write([]byte("chunk " + strconv.Itoa(i) + "\n"))
			if fl != nil {
				fl.Flush()
			}
		}
	})

	root.HandleFunc("/status/{code}", func(w http.ResponseWriter, r *http.Request) {
		code, err := strconv.Atoi(r.PathValue("code"))
		if err != nil || code < 200 || code > 599 {
			apiError(w, 400, "code must be 200..599")
			return
		}
		if code == 204 || code == 304 {
			w.WriteHeader(code)
			return
		}
		writeJSON(w, code, map[string]any{"status": code})
	})

	// Failure endpoints at the top level too: /flaky?rate=0.3&code=503, /flaky/nth?n=5,
	// /flaky/drop, /flaky/truncate, /flaky/badjson.
	flaky, _ := Handler(Flaky, so)
	root.Handle("/flaky", flaky)
	root.Handle("/flaky/", flaky)

	root.Handle("/ws", ws)
	root.Handle("/ws/", ws)
	root.Handle("/m/", http.StripPrefix("/m", Combined(SuiteOptions{})))

	// Behaviour shaping applies to the skeleton routes only, never to /m/, /__stats or /healthz.
	var mu sync.Mutex
	var tokens float64
	last := time.Now()
	burst := 0.0
	if o.RateLimitRPS > 0 {
		burst = o.RateLimitRPS / 5
		if burst < 1 {
			burst = 1
		}
		tokens = burst
	}
	shaped := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		if strings.HasPrefix(p, "/m/") || p == "/__stats" || p == "/healthz" || p == "/health" || strings.HasPrefix(p, "/ws") {
			root.ServeHTTP(w, r)
			return
		}
		if o.RateLimitRPS > 0 {
			mu.Lock()
			now := time.Now()
			tokens += now.Sub(last).Seconds() * o.RateLimitRPS
			if tokens > burst {
				tokens = burst
			}
			last = now
			ok := tokens >= 1
			if ok {
				tokens--
			}
			mu.Unlock()
			if !ok {
				w.Header().Set("retry-after", "1")
				apiError(w, 429, "rate limit exceeded")
				return
			}
		}
		d := o.Latency
		if o.Jitter > 0 {
			d += time.Duration(g.Float() * float64(o.Jitter))
		}
		if !sleepCtx(r, clampDur(d, 30*time.Second)) {
			return
		}
		if o.ErrorRate > 0 && g.Float() < o.ErrorRate {
			apiError(w, 500, "injected failure")
			return
		}
		root.ServeHTTP(w, r)
	})
	return withStats("mock", shaped)
}
