package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/lumiocraft/classload/internal/cluster"
	"github.com/lumiocraft/classload/internal/dashboard"
	"github.com/lumiocraft/classload/internal/engine"
	"github.com/lumiocraft/classload/internal/graphqlx"
	"github.com/lumiocraft/classload/internal/grpcx"
	"github.com/lumiocraft/classload/internal/httpx"
	"github.com/lumiocraft/classload/internal/metrics"
	"github.com/lumiocraft/classload/internal/proto"
	"github.com/lumiocraft/classload/internal/report"
	"github.com/lumiocraft/classload/internal/safety"
	"github.com/lumiocraft/classload/internal/scenario"
	"github.com/lumiocraft/classload/internal/spec"
	"github.com/lumiocraft/classload/internal/wsx"
)

// cmdServe starts the live dashboard. Runs started from the browser go through
// the same safety.Check as `classload run`. For a non-local target the host
// typed in the UI (safety.host) counts as the --yes confirmation, but the
// allowlist still comes from this command's --allow flags, so an operator
// decides what the browser may reach.
func cmdServe(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprint(stderr, "usage: classload serve [--listen addr] [safety flags]\n\nLive dashboard. Binds to loopback by default; any other address prints a warning.\n\n")
		fs.PrintDefaults()
	}
	listen := fs.String("listen", "127.0.0.1:7979", "address to listen on")
	promRW := fs.String("prom-remote-write", "", "Prometheus remote-write `URL`: push run metrics every interval (also CLASSLOAD_PROM_REMOTE_WRITE)")
	otelEP := fs.String("otel-endpoint", "", "OTLP/HTTP receiver base `URL`: push run metrics as JSON every interval (also CLASSLOAD_OTEL_ENDPOINT)")
	pprofAddr := fs.String("pprof", "", "serve pprof on this loopback address; off by default")
	// The environment fallback is read after parsing, not used as the flag
	// default: PrintDefaults would print the token into --help output.
	token := fs.String("token", "", "access token, required when --listen is not loopback (or set CLASSLOAD_TOKEN)")
	var sf safetyFlags
	sf.register(fs)
	workers := fs.String("workers", "", "comma separated worker addresses: runs started from the browser go to these workers (see docs/CLUSTER.md)")
	tokenFile := fs.String("token-file", "", "with --workers: file holding the cluster token (or set CLASSLOAD_TOKEN)")
	ca := fs.String("ca", "", "with --workers: certificate the workers present (pins them)")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return exitOK
		}
		return exitUsage
	}
	if *promRW == "" {
		*promRW = os.Getenv("CLASSLOAD_PROM_REMOTE_WRITE")
	}
	if *otelEP == "" {
		*otelEP = os.Getenv("CLASSLOAD_OTEL_ENDPOINT")
	}
	if *token == "" {
		*token = os.Getenv("CLASSLOAD_TOKEN")
	}

	o, err := sf.options()
	if err != nil {
		fmt.Fprintln(stderr, "classload serve:", err)
		return exitUsage
	}
	stopPprof, perr := startPprof(*pprofAddr, stderr)
	if perr != nil {
		fmt.Fprintln(stderr, "classload serve:", perr)
		return exitUsage
	}
	defer stopPprof()
	c := &serveCtl{opts: o, promURL: *promRW, otelURL: *otelEP}
	if *workers != "" {
		tok, err := serveClusterToken(*tokenFile, *token)
		if err != nil {
			fmt.Fprintln(stderr, "classload serve:", err)
			return exitUsage
		}
		for _, u := range strings.Split(*workers, ",") {
			if u = strings.TrimSpace(u); u != "" {
				c.workers = append(c.workers, u)
			}
		}
		c.token, c.ca = tok, *ca
		if _, err := cluster.NewCluster(cluster.Options{Token: tok, CAFile: *ca}); err != nil {
			fmt.Fprintln(stderr, "classload serve:", err)
			return exitUsage
		}
	}
	if h, _, herr := net.SplitHostPort(*listen); herr != nil {
		fmt.Fprintln(stderr, "classload serve: --listen:", herr)
		return exitUsage
	} else if !dashboard.IsLocalHost(h) && *token == "" {
		fmt.Fprintf(stderr, "classload serve: listening on %s needs an access token: anyone who can reach it could start runs. Use --token (or CLASSLOAD_TOKEN), or listen on 127.0.0.1\n", *listen)
		return exitUsage
	}
	c.srv = dashboard.New(c)
	c.srv.Token = *token
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	fmt.Fprintln(stdout, "dashboard on http://"+*listen+" (ctrl-c to stop)")
	if err := c.srv.ListenAndServe(ctx, *listen); err != nil {
		fmt.Fprintln(stderr, "classload serve:", err)
		return exitInternal
	}
	c.stopRun()
	return exitOK
}

type serveCtl struct {
	opts    safety.Options
	srv     *dashboard.Srv
	promURL string
	otelURL string

	// cluster mode: set by --workers
	workers []string
	token   string
	ca      string

	mu     sync.Mutex
	cancel context.CancelFunc
	done   chan struct{}
	result []byte
}

func (c *serveCtl) Result() ([]byte, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.result, c.result != nil
}

func (c *serveCtl) Stop() error {
	c.mu.Lock()
	cancel := c.cancel
	c.mu.Unlock()
	if cancel == nil {
		return dashboard.ErrNoRun
	}
	cancel()
	return nil
}

func (c *serveCtl) stopRun() {
	c.mu.Lock()
	cancel, done := c.cancel, c.done
	c.mu.Unlock()
	if cancel != nil {
		cancel()
		<-done
	}
}

func (c *serveCtl) Start(_ context.Context, req dashboard.RunRequest) error {
	var t *spec.Test
	var err error
	switch {
	case req.YAML != "":
		t, err = scenario.Load("dashboard.yaml", strings.NewReader(req.YAML))
	case req.TestFile != "":
		var path string
		if path, err = serveTestPath(req.TestFile); err == nil {
			var f *os.File
			if f, err = os.Open(path); err == nil {
				t, err = scenario.Load(req.TestFile, f)
				f.Close()
			} else {
				err = errors.New("cannot open the test file")
			}
		}
	default:
		return fmt.Errorf("%w: send yaml or test_file", dashboard.ErrInvalid)
	}
	if err != nil {
		return fmt.Errorf("%w: %v", dashboard.ErrInvalid, err)
	}
	o := c.opts
	o.YesHost = t.Safety.Host
	d := safety.Check(t, o)
	if err := d.Err(); err != nil {
		return fmt.Errorf("%w: %v", dashboard.ErrRefused, err)
	}
	hopt, herr := httpx.FromTest(t)
	if herr != nil {
		return fmt.Errorf("%w: %v", dashboard.ErrRefused, herr)
	}
	hopt.AllowHost = func(h string) bool { return safety.AllowedRequestHost(d, h, o, t) }
	hopt.Control = safety.DialControlFor(d, o)
	c.mu.Lock()
	if c.cancel != nil {
		c.mu.Unlock()
		return dashboard.ErrBusy
	}
	ctx, cancel := context.WithCancel(context.Background())
	c.cancel, c.done = cancel, make(chan struct{})
	done := c.done
	c.mu.Unlock()

	if len(c.workers) > 0 {
		c.startCluster(ctx, cancel, done, t, o)
		return nil
	}
	hx := httpx.New(hopt)
	store := metrics.NewStore()
	tel := metrics.NewTelemetry(t.Name, c.promURL, c.otelURL)
	cfg := engine.Config{Test: t, Options: o, Decision: d, Transports: map[string]proto.Transport{"http": hx, "ws": wsx.New(wsx.Options{AllowHost: hopt.AllowHost, Control: hopt.Control, OnRefuse: hopt.OnRefuse, TLSConfig: hopt.TLSConfig, Authorize: hx.AuthorizeRequest, Secrets: hx.Secrets}), "graphql": graphqlx.New(hopt), "grpc": grpcx.New(grpcx.Options{AllowHost: hopt.AllowHost, Control: hopt.Control, OnRefuse: hopt.OnRefuse, InsecureSkipVerify: hopt.InsecureSkipVerify, Timeout: hopt.Timeout})}, Store: store,
		OnTick: func(k engine.Tick) {
			c.srv.Publish(c.event(k, t, store))
			tel.Push(telemetryPoint(k, store.Snapshot()))
		}}
	go func() {
		defer close(done)
		res, err := engine.Run(ctx, cfg)
		c.mu.Lock()
		c.cancel = nil
		c.mu.Unlock()
		if err != nil {
			c.srv.Publish(dashboard.Event{T: time.Now().UnixMilli(), State: "aborted", Message: err.Error()})
			return
		}
		if doc, err := report.Build(t, res); err == nil {
			if b, err := json.Marshal(doc); err == nil {
				c.mu.Lock()
				c.result = b
				c.mu.Unlock()
			}
		}
		last := c.event(engine.Tick{T: time.Now(), Elapsed: res.Ended.Sub(res.Started), State: res.State,
			Total: res.Snapshot.Total.Count, Dropped: res.Snapshot.Total.Dropped}, t, store)
		last.State = string(res.State)
		if res.AbortedBy != "" {
			last.Message = "aborted by threshold: " + res.AbortedBy
		}
		c.srv.Publish(last)
	}()
	return nil
}

func (c *serveCtl) event(k engine.Tick, t *spec.Test, store *metrics.Store) dashboard.Event {
	e := c.eventSnap(k, t, store.Snapshot())
	e.Hist = make([]float64, metrics.NBuckets)
	for i, n := range store.Buckets() {
		e.Hist[i] = float64(n)
	}
	return e
}

func (c *serveCtl) eventSnap(k engine.Tick, t *spec.Test, snap metrics.Snapshot) dashboard.Event {
	e := dashboard.Event{T: k.T.UnixMilli(), State: string(k.State), VUs: k.VUs, RPS: k.RPS, Err: k.ErrPct,
		P50: msf(k.P50), P95: msf(k.P95), P99: msf(k.P99), P999: msf(k.P999), Total: snap.Total.Count, Dropped: k.Dropped, Elapsed: k.Elapsed.Seconds(),
		P95Service: msf(k.P95Service), Saturated: k.Saturated, SaturateWhy: k.SaturateReason}
	if k.GenRSSMB > 0 { // sampled (cluster ticks carry no generator stats)
		cpu, rss, fds, gr := k.GenCPU, k.GenRSSMB, k.GenFDs, k.GenGoroutines
		e.GenCPU, e.GenRSSMB, e.GenFDs, e.GenGoroutines = &cpu, &rss, &fds, &gr
	}
	codes := map[string]float64{}
	for code, n := range snap.Total.Status {
		switch {
		case code >= 200 && code < 300:
			codes["2xx"] += float64(n)
		case code >= 300 && code < 400:
			codes["3xx"] += float64(n)
		case code >= 400 && code < 500:
			codes["4xx"] += float64(n)
		case code >= 500:
			codes["5xx"] += float64(n)
		}
	}
	// "fail" counts transport failures only. Responses with a bad status are already
	// in the status buckets above (the engine also tags them ErrStatus), so counting
	// every error here would show them twice.
	for kind, n := range snap.Total.Errors {
		if kind != metrics.ErrStatus && kind != metrics.ErrCheck && kind != metrics.ErrNone {
			codes["fail"] += float64(n)
		}
	}
	e.Codes = codes
	// Fail split by kind for the Responses panel (dashboard owner's keys):
	// dial timeout reset fd network check, plus dropped. Status stays in codes.
	if len(snap.Total.Errors) > 0 || k.Dropped > 0 {
		e.Errors = map[string]int64{}
		for kind, n := range snap.Total.Errors {
			if kind != metrics.ErrNone && kind != metrics.ErrStatus && n > 0 {
				e.Errors[string(kind)] = n
			}
		}
		if k.Dropped > 0 {
			e.Errors["dropped"] = k.Dropped
		}
		if len(e.Errors) == 0 {
			e.Errors = nil
		}
	}
	if k.Dropped > 0 {
		e.Warn = fmt.Sprintf("Load generator dropped %d iterations. Latency may be understated. Lower the rate or raise vu_pool.", k.Dropped)
	}
	for _, th := range t.Thresholds {
		r := engine.EvalThreshold(snap, th)
		e.Thresholds = append(e.Thresholds, dashboard.ThresholdLive{Name: thresholdText(th), Pass: r.Pass, Actual: r.Actual, Unit: r.Unit, Pending: r.Pending || r.NoData})
	}
	return e
}

func msf(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }

// telemetryPoint converts a live tick + store snapshot into an export point.
func telemetryPoint(k engine.Tick, snap metrics.Snapshot) metrics.TelemetryPoint {
	p := metrics.TelemetryPoint{
		T: k.T, Requests: snap.Total.Count, Dropped: k.Dropped,
		Failures: map[string]int64{},
		LatencyMS: map[string]float64{
			"0.5": msf(k.P50), "0.95": msf(k.P95), "0.99": msf(k.P99), "0.999": msf(k.P999)},
		SvcP95MS: msf(k.P95Service), VUs: k.VUs,
		GenCPU: k.GenCPU, GenRSSMB: k.GenRSSMB, GenFDs: k.GenFDs,
		GenGoroutines: k.GenGoroutines, Saturated: k.Saturated,
	}
	for kind, n := range snap.Total.Errors {
		if kind != metrics.ErrNone {
			p.Failures[string(kind)] = n
		}
	}
	return p
}

var _ = errors.New

// startCluster runs the test on the workers and publishes the merged view,
// with the per-worker breakdown, in every Event. The safety check has already
// passed here; the coordinator and every worker check again.
func (c *serveCtl) startCluster(ctx context.Context, cancel context.CancelFunc, done chan struct{}, t *spec.Test, o safety.Options) {
	var (
		mu   sync.Mutex
		ws   []dashboard.WorkerLive
		snap metrics.Snapshot
	)
	tel := metrics.NewTelemetry(t.Name, c.promURL, c.otelURL)
	co, err := cluster.NewCluster(cluster.Options{Token: c.token, CAFile: c.ca, YesHost: o.YesHost, Allow: o.Allowlist, Deny: o.Deny,
		Caps: o.Caps, RaisedCaps: o.RaisedCaps,
		OnWorkers: func(rs []cluster.WorkerResult) {
			live := make([]dashboard.WorkerLive, len(rs))
			for i, r := range rs {
				live[i] = workerLive(r)
			}
			mu.Lock()
			ws = live
			mu.Unlock()
		},
		OnSnapshot: func(s metrics.Snapshot) { mu.Lock(); snap = s; mu.Unlock() }})
	go func() {
		defer close(done)
		defer cancel()
		fail := func(msg string) {
			c.mu.Lock()
			c.cancel = nil
			c.mu.Unlock()
			c.srv.Publish(dashboard.Event{T: time.Now().UnixMilli(), State: "aborted", Message: msg})
		}
		if err != nil {
			fail(err.Error())
			return
		}
		det, err := co.RunDetailed(ctx, t, c.workers, func(k engine.Tick) {
			mu.Lock()
			e := c.eventSnap(k, t, snap)
			e.Workers = append([]dashboard.WorkerLive(nil), ws...)
			mergeWorkerGen(&e, e.Workers)
			point := telemetryPoint(k, snap)
			mu.Unlock()
			c.srv.Publish(e)
			tel.Push(point)
		})
		if det == nil {
			fail(errString(err))
			return
		}
		res := det.Result
		c.mu.Lock()
		c.cancel = nil
		c.mu.Unlock()
		if doc, err := report.Build(t, res); err == nil {
			if b, err := json.Marshal(doc); err == nil {
				c.mu.Lock()
				c.result = b
				c.mu.Unlock()
			}
		}
		last := c.eventSnap(engine.Tick{T: time.Now(), Elapsed: res.Ended.Sub(res.Started), State: res.State,
			Total: res.Snapshot.Total.Count, Dropped: res.Snapshot.Total.Dropped}, t, res.Snapshot)
		last.State = string(res.State)
		for _, w := range det.Workers {
			last.Workers = append(last.Workers, workerLive(w))
		}
		switch {
		case det.Degraded:
			last.State = "aborted"
			last.Message = "a worker was lost or failed: the result is partial and does not count as a pass"
		case res.AbortedBy != "":
			last.Message = "aborted by threshold: " + res.AbortedBy
		}
		c.srv.Publish(last)
	}()
}

// mergeWorkerGen fills the Event's generator strip from the per-worker view
// of a cluster run: max per numeric field (limits are per process, so the
// worst worker is the bottleneck) and saturated if any worker is. Leaves the
// strip empty until at least one worker has reported generator stats.
func mergeWorkerGen(e *dashboard.Event, ws []dashboard.WorkerLive) {
	var cpu, rss float64
	var fds, gr int
	seen := false
	for _, w := range ws {
		if w.GenRSSMB <= 0 {
			continue // no gen sample from this worker yet
		}
		seen = true
		cpu = max(cpu, w.GenCPU)
		rss = max(rss, w.GenRSSMB)
		fds = max(fds, w.GenFDs)
		gr = max(gr, w.GenGoroutines)
		if w.Saturated && !e.Saturated {
			e.Saturated = true
			e.SaturateWhy = w.ID + ": " + w.SaturateWhy
		}
	}
	if !seen {
		return
	}
	e.GenCPU, e.GenRSSMB, e.GenFDs, e.GenGoroutines = &cpu, &rss, &fds, &gr
}

func workerLive(r cluster.WorkerResult) dashboard.WorkerLive {
	return dashboard.WorkerLive{URL: r.URL, ID: r.ID, State: r.State, Error: r.Error, Requests: r.Requests, Failed: r.Failed,
		AvgRPS: r.AvgRPS, ClockOffsetMS: r.OffsetMs, Skew: fmt.Sprintf("%.2f", r.Skew), SkewFlag: r.SkewFlag,
		VUs: r.VUs, RPS: r.RPS, P95MS: r.P95, ErrPct: r.Err,
		GenCPU: r.GenCPU, GenRSSMB: r.GenRSSMB, GenFDs: r.GenFDs, GenGoroutines: r.GenGoroutines,
		Saturated: r.Saturated, SaturateWhy: r.SaturateReason}
}

// serveClusterToken reads the secret the workers share. It is not the dashboard's
// access token: CLASSLOAD_TOKEN is what `serve --token` uses, so the cluster
// token here comes from --token-file or CLASSLOAD_CLUSTER_TOKEN only, and the
// two must differ (the browser side must never hold the workers' secret).
func serveClusterToken(file, dashboardToken string) (string, error) {
	tok := ""
	if file != "" {
		b, err := os.ReadFile(file)
		if err != nil {
			return "", err
		}
		tok = strings.TrimSpace(string(b))
	} else {
		tok = strings.TrimSpace(os.Getenv("CLASSLOAD_CLUSTER_TOKEN"))
	}
	if tok == "" {
		return "", errors.New("--workers needs the cluster token: pass --token-file or set CLASSLOAD_CLUSTER_TOKEN (CLASSLOAD_TOKEN is the dashboard's own access token)")
	}
	if tok == dashboardToken {
		return "", errors.New("the cluster token must differ from the dashboard access token (--token / CLASSLOAD_TOKEN)")
	}
	return tok, nil
}

// serveTestPath limits test_file to a .yaml/.yml/.json file inside the directory
// serve was started from, so the browser cannot make the server read (or echo
// parse errors about) arbitrary files.
func serveTestPath(name string) (string, error) {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".yaml", ".yml", ".json":
	default:
		return "", errors.New("test_file must be a .yaml, .yml or .json file")
	}
	cwd, err := filepath.Abs(".")
	if err != nil {
		return "", errors.New("cannot resolve the working directory")
	}
	if real, e := filepath.EvalSymlinks(cwd); e == nil {
		cwd = real
	}
	p := name
	if !filepath.IsAbs(p) {
		p = filepath.Join(cwd, p)
	}
	if real, e := filepath.EvalSymlinks(p); e == nil {
		p = real
	}
	rel, err := filepath.Rel(cwd, p)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", errors.New("test_file must be inside the directory serve was started from")
	}
	return p, nil
}
