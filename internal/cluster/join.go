package cluster

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/lumiocraft/classload/internal/engine"
	"github.com/lumiocraft/classload/internal/safety"
	"github.com/lumiocraft/classload/internal/spec"
)

// JoinRequest is a worker's heartbeat to a Registry.
type JoinRequest struct {
	URL  string `json:"url"` // where the coordinator reaches this worker
	ID   string `json:"id"`
	Busy bool   `json:"busy"`
}

type member struct {
	JoinRequest
	seen time.Time
}

// Registry lets workers find the coordinator: a worker started with the same
// token and the registry's address reports in every few seconds, and the
// coordinator runs on whoever has reported recently. It carries no authority
// of its own. Joining needs the shared token, and every safety rule is still
// applied by the coordinator and by each worker.
type Registry struct {
	token string
	ttl   time.Duration
	mu    sync.Mutex
	m     map[string]member
	// Now is replaced in tests.
	Now func() time.Time
}

// NewRegistry makes a registry. A worker that has not reported for ttl (default 15 s) is dropped.
func NewRegistry(token string, ttl time.Duration) (*Registry, error) {
	if len(token) < 16 {
		return nil, errors.New("the token must be at least 16 characters")
	}
	if ttl <= 0 {
		ttl = 15 * time.Second
	}
	return &Registry{token: token, ttl: ttl, m: map[string]member{}, Now: time.Now}, nil
}

// checkWorkerURL parses the address the way net/http will, so a trick such as
// http://localhost:1@evil.example.net cannot pass as loopback while the token
// goes to evil.example.net. Only https, or http to a loopback host, is accepted;
// user info, queries, fragments and backslashes are refused.
func checkWorkerURL(w string) error {
	u, err := url.Parse(w)
	if err != nil || u.Host == "" {
		return fmt.Errorf("worker address %q is not a valid URL", w)
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" || strings.ContainsAny(w, "\\ \t\r\n") {
		return fmt.Errorf("worker address %q must be plain scheme://host:port with no user info, query or fragment", w)
	}
	h, err := safety.CanonHost(u.Hostname())
	if err != nil {
		return fmt.Errorf("worker address %q refused: %v", w, err)
	}
	switch u.Scheme {
	case "https":
		return nil
	case "http":
		if safety.IsLocal(h) {
			return nil
		}
		return fmt.Errorf("worker %s has no TLS and is not on loopback: the token would cross the network in clear text. Use https with a certificate", w)
	}
	return fmt.Errorf("worker address %q must start with https:// (or http:// for loopback)", w)
}

// Handler serves POST /v1/join and GET /v1/workers.
func (r *Registry) Handler() http.Handler {
	mux := http.NewServeMux()
	authed := func(h http.HandlerFunc) http.HandlerFunc {
		return func(rw http.ResponseWriter, q *http.Request) {
			if subtle.ConstantTimeCompare([]byte(q.Header.Get("Authorization")), []byte("Bearer "+r.token)) != 1 {
				time.Sleep(250 * time.Millisecond)
				writeErr(rw, http.StatusUnauthorized, "bad or missing token")
				return
			}
			h(rw, q)
		}
	}
	mux.HandleFunc("POST /v1/join", authed(func(rw http.ResponseWriter, q *http.Request) {
		var jr JoinRequest
		if err := json.NewDecoder(http.MaxBytesReader(rw, q.Body, 4096)).Decode(&jr); err != nil {
			writeErr(rw, 400, "bad request body")
			return
		}
		jr.URL = strings.TrimRight(jr.URL, "/")
		if err := checkWorkerURL(jr.URL); err != nil {
			writeErr(rw, 400, err.Error())
			return
		}
		r.mu.Lock()
		r.m[jr.URL] = member{JoinRequest: jr, seen: r.Now()}
		r.mu.Unlock()
		writeJSON(rw, 200, map[string]any{"ok": true, "ttl_seconds": r.ttl.Seconds()})
	}))
	mux.HandleFunc("GET /v1/workers", authed(func(rw http.ResponseWriter, q *http.Request) {
		writeJSON(rw, 200, map[string]any{"workers": r.Live()})
	}))
	return mux
}

// Live lists the workers that reported within the ttl and are not busy.
func (r *Registry) Live() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for u, m := range r.m {
		if r.Now().Sub(m.seen) > r.ttl {
			delete(r.m, u)
			continue
		}
		if !m.Busy {
			out = append(out, u)
		}
	}
	sort.Strings(out)
	return out
}

// Wait blocks until at least n workers are live, then returns them (stable order).
func (r *Registry) Wait(ctx context.Context, n int) ([]string, error) {
	if n < 1 {
		n = 1
	}
	tk := time.NewTicker(100 * time.Millisecond)
	defer tk.Stop()
	for {
		if l := r.Live(); len(l) >= n {
			return l, nil
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("waiting for %d workers: %d joined: %w", n, len(r.Live()), ctx.Err())
		case <-tk.C:
		}
	}
}

// Serve listens for joins. Same transport rules as a worker: TLS, or loopback.
func (r *Registry) Serve(ctx context.Context, addr, certFile, keyFile string, insecureNetwork bool, ready func(addr string)) error {
	if (certFile == "") != (keyFile == "") {
		return errors.New("give both a certificate and a key, or neither")
	}
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("bad listen address: %w", err)
	}
	if !safety.IsLocal(strings.ToLower(host)) && certFile == "" && !insecureNetwork {
		return fmt.Errorf("refusing to listen on %s without TLS", addr)
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: r.Handler(), ReadHeaderTimeout: 10 * time.Second}
	if ready != nil {
		ready(ln.Addr().String())
	}
	go func() {
		<-ctx.Done()
		sc, c := context.WithTimeout(context.Background(), 3*time.Second)
		defer c()
		srv.Shutdown(sc)
	}()
	if certFile != "" {
		err = srv.ServeTLS(ln, certFile, keyFile)
	} else {
		err = srv.Serve(ln)
	}
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// RunJoined waits for at least min workers to have joined (or ctx to end),
// then runs the test on them.
func (c *Cluster) RunJoined(ctx context.Context, reg *Registry, min int, t *spec.Test, onTick func(engine.Tick)) (*Detail, error) {
	ws, err := reg.Wait(ctx, min)
	if err != nil {
		return nil, err
	}
	return c.RunDetailed(ctx, t, ws, onTick)
}

// heartbeat runs on a worker: it tells the registry where it can be reached.
func (w *WorkerServer) heartbeat(ctx context.Context, self string) {
	client := w.opt.JoinClient
	if client == nil {
		tc, err := clientTLS(w.opt.JoinCAFile)
		if err != nil {
			return
		}
		client = &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: tc}}
	}
	every := w.opt.JoinEvery
	if every <= 0 {
		every = 5 * time.Second
	}
	url := strings.TrimRight(w.opt.JoinURL, "/") + "/v1/join"
	send := func() {
		b, _ := json.Marshal(JoinRequest{URL: self, ID: w.opt.ID, Busy: w.busy()})
		req, err := http.NewRequestWithContext(ctx, "POST", url, bytes.NewReader(b))
		if err != nil {
			return
		}
		req.Header.Set("Authorization", "Bearer "+w.token)
		req.Header.Set("Content-Type", "application/json")
		if resp, err := client.Do(req); err == nil {
			resp.Body.Close()
		}
	}
	send()
	tk := time.NewTicker(every)
	defer tk.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tk.C:
			send()
		}
	}
}
