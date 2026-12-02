package cluster

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/lumiocraft/classload/internal/engine"
	"github.com/lumiocraft/classload/internal/graphqlx"
	"github.com/lumiocraft/classload/internal/grpcx"
	"github.com/lumiocraft/classload/internal/httpx"
	"github.com/lumiocraft/classload/internal/metrics"
	"github.com/lumiocraft/classload/internal/proto"
	"github.com/lumiocraft/classload/internal/safety"
	"github.com/lumiocraft/classload/internal/spec"
	"github.com/lumiocraft/classload/internal/wsx"
)

// WorkerOptions configures a worker process. Everything that limits what the
// worker will do is set here, by flags at start-up, never by the coordinator.
type WorkerOptions struct {
	ID       string
	Version  string
	CertFile string // TLS certificate and key; both or neither
	KeyFile  string
	Allow    []string // hosts this worker may hit besides loopback
	Deny     []string
	Caps     safety.Caps
	// RaisedCaps names the flags the user passed to lift a default cap.
	RaisedCaps []string
	// AllowInsecureNetwork permits listening beyond loopback without TLS. The
	// token then crosses the network in clear text: closed lab networks only.
	AllowInsecureNetwork bool
	// IdleStop is how long a run may go unpolled before the worker stops its own
	// load. Default 15 seconds.
	IdleStop time.Duration

	// JoinURL is a Registry address. When set, the worker reports to it every
	// JoinEvery (default 5 s) so the coordinator can find it. AdvertiseURL is
	// where the coordinator reaches this worker; it is required when the
	// listen address is not a concrete loopback or host address.
	JoinURL      string
	AdvertiseURL string
	JoinCAFile   string // pin the registry's certificate
	JoinEvery    time.Duration
	JoinClient   *http.Client // tests only

	// Transports builds the protocol clients for a run (httpx, wsx). Feeders
	// builds the data feeders for a share. Run defaults to engine.Run.
	Transports func() map[string]proto.Transport
	Feeders    func(t *spec.Test, index, count int) (map[string]engine.Feeder, error)
	Run        func(ctx context.Context, cfg engine.Config) (*engine.Result, error)
}

// WorkerServer implements Worker.
type WorkerServer struct {
	opt   WorkerOptions
	token string
	mu    sync.Mutex
	cur   *workerRun
}

type workerRun struct {
	id       string
	cancel   context.CancelFunc
	done     chan struct{}
	store    *metrics.Store
	state    string
	err      string
	tick     engine.Tick
	final    *metrics.Export
	lastPoll time.Time
	cached   metrics.Export
	cachedAt time.Time
}

func NewWorkerServer(opt WorkerOptions) *WorkerServer {
	if opt.IdleStop <= 0 {
		opt.IdleStop = 15 * time.Second
	}
	if opt.ID == "" {
		opt.ID = "worker-" + GenerateToken()[:6]
	}
	if opt.Run == nil {
		opt.Run = engine.Run
	}
	return &WorkerServer{opt: opt}
}

// Serve implements Worker.
func (w *WorkerServer) Serve(ctx context.Context, addr, token string) error {
	return w.ServeReady(ctx, addr, token, nil)
}

// ServeReady is Serve with a callback that receives the bound address.
func (w *WorkerServer) ServeReady(ctx context.Context, addr, token string, ready func(addr string)) error {
	if len(token) < 16 {
		return errors.New("the token must be at least 16 characters (classload can generate one)")
	}
	if (w.opt.CertFile == "") != (w.opt.KeyFile == "") {
		return errors.New("give both a certificate and a key, or neither")
	}
	if addr == "" {
		addr = "127.0.0.1:7070"
	}
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("bad listen address: %w", err)
	}
	if !safety.IsLocal(strings.ToLower(host)) && w.opt.CertFile == "" && !w.opt.AllowInsecureNetwork {
		return fmt.Errorf("refusing to listen on %s without TLS: pass a certificate, listen on 127.0.0.1, or pass the explicit insecure-network flag", addr)
	}
	w.token = token
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: w.Handler(), ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second}
	if ready != nil {
		ready(ln.Addr().String())
	}
	if w.opt.JoinURL != "" {
		self := w.opt.AdvertiseURL
		if self == "" {
			scheme := "http://"
			if w.opt.CertFile != "" {
				scheme = "https://"
			}
			self = scheme + ln.Addr().String()
		}
		if err := checkWorkerURL(strings.TrimRight(self, "/")); err != nil {
			ln.Close()
			return fmt.Errorf("cannot advertise this worker: %w", err)
		}
		if err := checkWorkerURL(strings.TrimRight(w.opt.JoinURL, "/")); err != nil {
			ln.Close()
			return fmt.Errorf("registry address: %w", err)
		}
		go w.heartbeat(ctx, self)
	}
	go func() {
		<-ctx.Done()
		w.stopCurrent("worker shutting down")
		sc, c := context.WithTimeout(context.Background(), 5*time.Second)
		defer c()
		srv.Shutdown(sc)
	}()
	if w.opt.CertFile != "" {
		err = srv.ServeTLS(ln, w.opt.CertFile, w.opt.KeyFile)
	} else {
		err = srv.Serve(ln)
	}
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// Handler is the worker's HTTP API (exported for tests).
func (w *WorkerServer) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/info", w.auth(w.info))
	mux.HandleFunc("POST /v1/run", w.auth(w.start))
	mux.HandleFunc("GET /v1/run/{id}", w.auth(w.poll))
	mux.HandleFunc("POST /v1/run/{id}/stop", w.auth(w.stop))
	return mux
}

// SetToken is for tests that use Handler directly.
func (w *WorkerServer) SetToken(t string) { w.token = t }

func (w *WorkerServer) auth(h http.HandlerFunc) http.HandlerFunc {
	return func(rw http.ResponseWriter, r *http.Request) {
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+w.token)) != 1 || w.token == "" {
			time.Sleep(250 * time.Millisecond) // slows guessing down
			writeErr(rw, http.StatusUnauthorized, "bad or missing token")
			return
		}
		h(rw, r)
	}
}

func writeJSON(rw http.ResponseWriter, code int, v any) {
	rw.Header().Set("Content-Type", "application/json")
	rw.WriteHeader(code)
	json.NewEncoder(rw).Encode(v)
}

func writeErr(rw http.ResponseWriter, code int, msg string) {
	writeJSON(rw, code, map[string]string{"error": msg})
}

func (w *WorkerServer) busy() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.cur != nil && (w.cur.state == StatePending || w.cur.state == StateRunning)
}

func (w *WorkerServer) caps() safety.Caps {
	c := w.opt.Caps
	if c.MaxVUs == 0 {
		c.MaxVUs = safety.DefaultMaxVUs
	}
	if c.MaxRate == 0 {
		c.MaxRate = safety.DefaultMaxRate
	}
	if c.MaxRPS == 0 {
		c.MaxRPS = safety.DefaultMaxRPS
	}
	if c.MaxRunTime == 0 {
		c.MaxRunTime = safety.DefaultMaxTime
	}
	return c
}

func (w *WorkerServer) info(rw http.ResponseWriter, r *http.Request) {
	c := w.caps()
	writeJSON(rw, 200, Info{Protocol: ProtocolVersion, ID: w.opt.ID, Version: w.opt.Version, Now: time.Now().UnixNano(),
		MaxVUs: c.MaxVUs, MaxRate: c.MaxRate, MaxRPS: c.MaxRPS, MaxTime: c.MaxRunTime.String(), Busy: w.busy()})
}

func (w *WorkerServer) options() safety.Options {
	return safety.Options{Allowlist: w.opt.Allow, Deny: w.opt.Deny, Caps: w.opt.Caps, RaisedCaps: w.opt.RaisedCaps}
}

func (w *WorkerServer) start(rw http.ResponseWriter, r *http.Request) {
	var req RunRequest
	if err := json.NewDecoder(http.MaxBytesReader(rw, r.Body, 8<<20)).Decode(&req); err != nil {
		writeErr(rw, 400, "bad request body")
		return
	}
	if req.RunID == "" {
		writeErr(rw, 400, "missing run id")
		return
	}
	// A worker trusts only its own allowlist (set by flags at start-up), never
	// the one carried inside the test the coordinator sent.
	req.Test.Safety.Allowlist = nil
	o := w.options()
	o.YesHost = req.YesHost
	dec := safety.Check(&req.Test, o)
	if err := dec.Err(); err != nil {
		writeErr(rw, http.StatusForbidden, "refused by this worker's safety rules: "+err.Error())
		return
	}
	startAt := time.Unix(0, req.StartAt)
	if d := time.Until(startAt); d > 2*time.Minute || d < -10*time.Second {
		writeErr(rw, 400, "start time is not within a sensible window: the clocks may be far apart")
		return
	}
	w.mu.Lock()
	if w.cur != nil && (w.cur.state == StatePending || w.cur.state == StateRunning) {
		w.mu.Unlock()
		writeErr(rw, http.StatusConflict, "this worker is already running a test")
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	run := &workerRun{id: req.RunID, cancel: cancel, done: make(chan struct{}), store: metrics.NewStore(), state: StatePending, lastPoll: time.Now()}
	w.cur = run
	w.mu.Unlock()
	go w.execute(ctx, run, req, o, dec, startAt)
	writeJSON(rw, http.StatusAccepted, map[string]string{"run_id": req.RunID, "state": StatePending})
}

func (w *WorkerServer) setState(run *workerRun, state, msg string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	switch run.state {
	case StateDone, StateStopped, StateError:
		return
	}
	run.state, run.err = state, msg
}

func (w *WorkerServer) execute(ctx context.Context, run *workerRun, req RunRequest, o safety.Options, dec safety.Decision, startAt time.Time) {
	defer close(run.done)
	defer run.cancel()
	if d := time.Until(startAt); d > 0 {
		select {
		case <-time.After(d):
		case <-ctx.Done():
			w.setState(run, StateStopped, "stopped before start")
			return
		}
	}
	w.mu.Lock()
	run.state = StateRunning
	w.mu.Unlock()
	fig := Figures(&req.Test)
	limit := fig.RunTime
	if limit <= 0 {
		limit = o.Caps.MaxRunTime
		if limit <= 0 {
			limit = time.Hour
		}
	}
	rctx, rcancel := context.WithTimeout(ctx, limit+30*time.Second)
	defer rcancel()

	cfg := engine.Config{Test: &req.Test, Options: o, Decision: dec, Store: run.store, Seed: req.Seed,
		OnTick: func(t engine.Tick) { w.mu.Lock(); run.tick = t; w.mu.Unlock() }}
	if w.opt.Transports != nil {
		cfg.Transports = w.opt.Transports()
	} else {
		t := &req.Test
		hopt, herr := httpx.FromTest(t) // resolves ${ENV} auth placeholders here, on the worker
		if herr != nil {
			w.setState(run, StateError, "options: "+herr.Error())
			return
		}
		hopt.OnRefuse = func() {
			w.setState(run, StateError, "stopped: a request or redirect targeted a host this worker's safety rules refuse")
			run.cancel()
		}
		hopt.AllowHost = func(h string) bool { return safety.AllowedRequestHost(dec, h, o, t) }
		hopt.Control = safety.DialControlFor(dec, o)
		hx := httpx.New(hopt)
		defer hx.Shutdown()
		cfg.Transports = map[string]proto.Transport{"http": hx,
			"graphql": graphqlx.New(hopt),
			"grpc":    grpcx.New(grpcx.Options{AllowHost: hopt.AllowHost, Control: hopt.Control, OnRefuse: hopt.OnRefuse, InsecureSkipVerify: hopt.InsecureSkipVerify, Timeout: hopt.Timeout}),
			"ws": wsx.New(wsx.Options{AllowHost: hopt.AllowHost, Control: hopt.Control, OnRefuse: hopt.OnRefuse,
				TLSConfig: hopt.TLSConfig, Authorize: hx.AuthorizeRequest, Secrets: hx.Secrets})}
	}
	if w.opt.Feeders != nil {
		f, err := w.opt.Feeders(&req.Test, req.Index, req.Count)
		if err != nil {
			w.setState(run, StateError, "feeders: "+err.Error())
			return
		}
		cfg.Feeders = f
	}
	type out struct {
		res *engine.Result
		err error
	}
	ch := make(chan out, 1)
	go func() {
		defer func() {
			if p := recover(); p != nil {
				ch <- out{err: fmt.Errorf("engine crashed: %v", p)}
			}
		}()
		res, err := w.opt.Run(rctx, cfg)
		ch <- out{res, err}
	}()
	// watchdog: no poll for IdleStop means the coordinator is gone
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-tick.C:
			w.mu.Lock()
			silent := time.Since(run.lastPoll) > w.opt.IdleStop
			w.mu.Unlock()
			if silent {
				rcancel()
				<-ch
				w.freeze(run)
				w.setState(run, StateStopped, "the coordinator stopped polling, so this worker stopped its load")
				return
			}
		case o := <-ch:
			w.freeze(run)
			switch {
			case o.err != nil && !errors.Is(o.err, context.Canceled) && !errors.Is(o.err, context.DeadlineExceeded):
				w.setState(run, StateError, o.err.Error())
			case ctx.Err() != nil:
				w.setState(run, StateStopped, "stopped")
			default:
				w.setState(run, StateDone, "")
			}
			return
		}
	}
}

func (w *WorkerServer) freeze(run *workerRun) {
	e := run.store.Export()
	w.mu.Lock()
	run.final = &e
	w.mu.Unlock()
}

func (w *WorkerServer) poll(rw http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	w.mu.Lock()
	if w.cur == nil || w.cur.id != id {
		w.mu.Unlock()
		writeErr(rw, 404, "no such run on this worker")
		return
	}
	run := w.cur
	run.lastPoll = time.Now()
	st := Status{RunID: id, State: run.state, Error: run.err, Tick: run.tick}
	final := run.final
	if final == nil && time.Since(run.cachedAt) < 400*time.Millisecond {
		st.Export = run.cached
		w.mu.Unlock()
		writeJSON(rw, 200, st)
		return
	}
	w.mu.Unlock()
	if final != nil {
		st.Export = *final
	} else {
		e := run.store.Export()
		w.mu.Lock()
		run.cached, run.cachedAt = e, time.Now()
		w.mu.Unlock()
		st.Export = e
	}
	writeJSON(rw, 200, st)
}

func (w *WorkerServer) stop(rw http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	w.mu.Lock()
	run := w.cur
	w.mu.Unlock()
	if run == nil || run.id != id {
		writeErr(rw, 404, "no such run on this worker")
		return
	}
	w.stopRun(run, "stopped by the coordinator")
	writeJSON(rw, 200, map[string]string{"state": "stopping"})
}

func (w *WorkerServer) stopRun(run *workerRun, msg string) {
	run.cancel()
	select {
	case <-run.done:
	case <-time.After(5 * time.Second):
	}
	w.setState(run, StateStopped, msg)
}

func (w *WorkerServer) stopCurrent(msg string) {
	w.mu.Lock()
	run := w.cur
	w.mu.Unlock()
	if run != nil {
		w.stopRun(run, msg)
	}
}
