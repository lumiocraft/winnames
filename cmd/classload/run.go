package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/lumiocraft/classload/internal/ci"
	"github.com/lumiocraft/classload/internal/engine"
	"github.com/lumiocraft/classload/internal/graphqlx"
	"github.com/lumiocraft/classload/internal/grpcx"
	"github.com/lumiocraft/classload/internal/httpx"
	"github.com/lumiocraft/classload/internal/importer"
	"github.com/lumiocraft/classload/internal/metrics"
	"github.com/lumiocraft/classload/internal/mock"
	"github.com/lumiocraft/classload/internal/proto"
	"github.com/lumiocraft/classload/internal/safety"
	"github.com/lumiocraft/classload/internal/scenario"
	"github.com/lumiocraft/classload/internal/spec"
	"github.com/lumiocraft/classload/internal/wsx"
	grpccodes "google.golang.org/grpc/codes"
)

// Exit codes.
const (
	exitOK       = 0
	exitFailed   = 1
	exitUsage    = 2
	exitNotReady = 3
	exitRefused  = 4
	exitInternal = 5
)

type listFlag []string

func (l *listFlag) String() string     { return strings.Join(*l, ",") }
func (l *listFlag) Set(v string) error { *l = append(*l, v); return nil }

type safetyFlags struct {
	yes             string
	allow, deny     listFlag
	allowFile       string
	maxVUs          int
	maxRate, maxRPS float64
	maxTime         time.Duration
}

func (s *safetyFlags) register(fs *flag.FlagSet) {
	fs.StringVar(&s.yes, "yes", "", "confirm a non-local target by repeating its host:port")
	fs.Var(&s.allow, "allow", "host (or domain) the run may reach, repeatable; required for non-local targets")
	fs.StringVar(&s.allowFile, "allowlist-file", "", "file with one allowed host per line")
	fs.Var(&s.deny, "deny", "host the run must never reach, repeatable (also CLASSLOAD_DENY, comma separated)")
	fs.IntVar(&s.maxVUs, "max-vus", 0, "lift the VU cap (default 1000)")
	fs.Float64Var(&s.maxRate, "max-rate", 0, "lift the iterations-per-second cap (default 1000)")
	fs.Float64Var(&s.maxRPS, "max-rps", 0, "lift the estimated requests-per-second cap (default 2000)")
	fs.DurationVar(&s.maxTime, "max-time", 0, "lift the run length cap (default 1h)")
}

func (s *safetyFlags) options() (safety.Options, error) {
	o := safety.Options{YesHost: s.yes, Allowlist: append([]string{}, s.allow...), Deny: append([]string{}, s.deny...),
		Caps: safety.Caps{MaxVUs: s.maxVUs, MaxRate: s.maxRate, MaxRPS: s.maxRPS, MaxRunTime: s.maxTime}}
	if env := os.Getenv("CLASSLOAD_DENY"); env != "" {
		o.Deny = append(o.Deny, strings.Split(env, ",")...)
	}
	if s.allowFile != "" {
		b, err := os.ReadFile(s.allowFile)
		if err != nil {
			return o, err
		}
		for _, l := range strings.Split(string(b), "\n") {
			if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "#") {
				o.Allowlist = append(o.Allowlist, l)
			}
		}
	}
	if s.maxVUs > 0 {
		o.RaisedCaps = append(o.RaisedCaps, "--max-vus")
	}
	if s.maxRate > 0 {
		o.RaisedCaps = append(o.RaisedCaps, "--max-rate")
	}
	if s.maxRPS > 0 {
		o.RaisedCaps = append(o.RaisedCaps, "--max-rps")
	}
	if s.maxTime > 0 {
		o.RaisedCaps = append(o.RaisedCaps, "--max-time")
	}
	return o, nil
}

func loadTest(path string) (*spec.Test, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	t, err := scenario.Load(path, f)
	if err != nil {
		return nil, err
	}
	// Imported credentials are empty variables: fill them from the environment.
	if err := importer.MissingEnvError(importer.FillEnv(t, os.Getenv)); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return t, nil
}

// cmdRun runs a test. stdout/stderr are injected so tests can capture them.
func cmdRun(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprint(stderr, "usage: classload run <test.yaml> [flags]\n\nRuns the test. Non-local targets need safety.i_own_this in the file, --yes <host:port> and --allow <host>.\n\n")
		fs.PrintDefaults()
	}
	var sf safetyFlags
	sf.register(fs)
	summary := fs.String("summary-json", "", "write a run summary JSON (for classload gate) to this `path`")
	verbose := fs.Bool("v", false, "print the plan, the safety decision and per-step results")
	quiet := fs.Bool("quiet", false, "print only the final result")
	pprofAddr := fs.String("pprof", "", "serve pprof on this loopback address (for example 127.0.0.1:6060); off by default")
	promRW := fs.String("prom-remote-write", "", "Prometheus remote-write `URL`: push run metrics every interval (also CLASSLOAD_PROM_REMOTE_WRITE)")
	otelEP := fs.String("otel-endpoint", "", "OTLP/HTTP receiver base `URL`: push run metrics as JSON every interval (also CLASSLOAD_OTEL_ENDPOINT)")
	seed := fs.Int64("seed", 0, "random seed (0 means time-based)")
	var cf clusterFlags
	cf.register(fs)
	file, rest := splitFile(args)
	if err := fs.Parse(rest); err != nil {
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
	if file == "" && fs.NArg() > 0 {
		file = fs.Arg(0)
	}
	if file == "" {
		fmt.Fprint(stderr, "classload run: a test file is required\n\n")
		fs.Usage()
		return exitUsage
	}
	t, err := loadTest(file)
	if err != nil {
		fmt.Fprintln(stderr, "classload run:", err)
		return exitUsage
	}
	o, err := sf.options()
	if err != nil {
		fmt.Fprintln(stderr, "classload run:", err)
		return exitUsage
	}
	d := safety.Check(t, o)
	if err := d.Err(); err != nil {
		fmt.Fprintln(stderr, "classload run:", err)
		return exitRefused
	}
	stopPprof, perr := startPprof(*pprofAddr, stderr)
	if perr != nil {
		fmt.Fprintln(stderr, "classload run:", perr)
		return exitUsage
	}
	defer stopPprof()
	for _, w := range d.Warnings {
		fmt.Fprintln(stderr, "warning:", w)
	}
	if *verbose {
		printPlan(stdout, t, d, o)
	}
	if cf.active() {
		cctx, cstop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer cstop()
		return finishCluster(cctx, &cf, t, o, *seed, *quiet, *verbose, *summary, stdout, stderr)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, abort := context.WithCancel(ctx)
	defer abort()
	if t.Auth != nil {
		if lit := t.Auth.LiteralSecretFields(); len(lit) > 0 {
			fmt.Fprintf(stderr, "classload run: warning: auth %s holds a literal secret in the test file; use ${NAME} and set the environment variable instead (cluster runs refuse literal secrets)\n", strings.Join(lit, ", "))
		}
	}
	hopt, herr := httpx.FromTest(t)
	if herr != nil {
		fmt.Fprintln(stderr, "classload run:", herr)
		return exitUsage
	}
	hopt.OnRefuse = abort
	hopt.AllowHost = func(h string) bool { return safety.AllowedRequestHost(d, h, o, t) }
	hopt.Control = safety.DialControlFor(d, o)
	hx := httpx.New(hopt)
	feeders, ferr := loadFeeders(t)
	if ferr != nil {
		fmt.Fprintln(stderr, "classload run:", ferr)
		return exitUsage
	}
	tty := isTTY(stderr)
	store := metrics.NewStore()
	tel := metrics.NewTelemetry(t.Name, *promRW, *otelEP)
	cfg := engine.Config{Store: store, Feeders: feeders, Test: t, Options: o, Decision: d, Transports: map[string]proto.Transport{"http": hx, "ws": wsx.New(wsx.Options{AllowHost: hopt.AllowHost, Control: hopt.Control, OnRefuse: hopt.OnRefuse, TLSConfig: hopt.TLSConfig, Authorize: hx.AuthorizeRequest, Secrets: hx.Secrets}), "graphql": graphqlx.New(hopt), "grpc": grpcx.New(grpcx.Options{AllowHost: hopt.AllowHost, Control: hopt.Control, OnRefuse: hopt.OnRefuse, InsecureSkipVerify: hopt.InsecureSkipVerify, Timeout: hopt.Timeout})}, Seed: *seed}
	progress := func(k engine.Tick) {}
	if !*quiet {
		progress = func(k engine.Tick) {
			if k.State != engine.StateRunning {
				return
			}
			fmt.Fprintf(stderr, lineStart(tty)+"%4.0fs  vus=%-4d rps=%-7.0f err=%4.1f%%  p50=%v p95=%v p99=%v"+lineEnd(tty),
				k.Elapsed.Seconds(), k.VUs, k.RPS, k.ErrPct, k.P50.Round(time.Millisecond), k.P95.Round(time.Millisecond), k.P99.Round(time.Millisecond))
		}
	}
	cfg.OnTick = func(k engine.Tick) {
		progress(k)
		tel.Push(telemetryPoint(k, store.Snapshot()))
	}
	res, err := engine.Run(ctx, cfg)
	if !*quiet && tty {
		fmt.Fprintln(stderr)
	}
	if terr := tel.LastErr(); terr != nil {
		fmt.Fprintln(stderr, "classload run: telemetry muted:", terr)
	}
	if err != nil {
		fmt.Fprintln(stderr, "classload run:", err)
		return exitRefused
	}
	if *quiet {
		if hx.Refused() > 0 {
			fmt.Fprintln(stdout, refusedLine(hx.Refused()))
		} else {
			fmt.Fprintln(stdout, resultLine(res))
			printHighFailWarning(stdout, res)
		}
	} else {
		printResult(stdout, t, res, *verbose, hx.Refused())
		fmt.Fprint(stdout, rpsCapNote(res, cfg.Decision.Effective.MaxRPS))
	}
	if hx.Refused() > 0 {
		// Fail closed: a request to a host the safety rules refuse is never a passing run.
		fmt.Fprintln(stderr, "classload run: stopped: a step or redirect targeted a host the safety rules do not allow (add it with --allow only if you own it)")
		return exitRefused
	}
	if *summary != "" {
		if err := ci.WriteSummary(*summary, ci.FromResult(t.Name, res)); err != nil {
			fmt.Fprintln(stderr, "classload run: summary:", err)
			return exitInternal
		}
	}
	if all := res.Snapshot.Total; (all.Count-all.Dropped > 0 && all.Failed-all.Dropped >= all.Count-all.Dropped) || defaultFail(res) || !res.Passed() {
		return exitFailed
	}
	return exitOK
}

// splitFile lets the test file come before or after the flags.
func splitFile(args []string) (string, []string) {
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		return args[0], args[1:]
	}
	return "", args
}

// failRate is the share of sent requests that failed (drops excluded).
func failRate(r *engine.Result) float64 {
	s := r.Snapshot.Total
	sent := s.Count - s.Dropped
	if sent <= 0 {
		return 0
	}
	return float64(s.Failed-s.Dropped) / float64(sent)
}

// defaultFail is the verdict when no threshold was defined: more than half of
// the requests failing is a failed run, whatever the thresholds say.
func defaultFail(r *engine.Result) bool {
	return len(r.Thresholds) == 0 && failRate(r) > 0.5
}

const interruptedLine = "RESULT: interrupted (stopped before the planned end: the numbers are partial and this is not a pass)"

func resultLine(r *engine.Result) string {
	s := r.Snapshot.Total
	switch {
	case r.State == engine.StateAborted:
		return abortLine(r)
	case r.Interrupted():
		return interruptedLine
	case defaultFail(r):
		return fmt.Sprintf("RESULT: failed (%.1f%% of requests failed and no thresholds are defined)", failRate(r)*100)
	case s.Count-s.Dropped > 0 && s.Failed-s.Dropped >= s.Count-s.Dropped:
		return "RESULT: failed (every request failed)"
	case r.Passed() && hasWarnings(r):
		return "RESULT: passed with warnings (see the WARNING lines: drops, network errors or no requests that no threshold covers)"
	case r.Passed():
		return "RESULT: passed"
	}
	return "RESULT: failed"
}

// abortLine is the verdict for a run that stopped itself, for example when a
// threshold with abort_on_fail tripped: what tripped and how far the run got.
// It is shown before "every request failed" so the cause is not hidden.
func abortLine(r *engine.Result) string {
	return fmt.Sprintf("ABORTED: %s after %.1fs", r.AbortedBy, r.Ended.Sub(r.Started).Seconds())
}

// refusedLine is the verdict when the safety rules stopped requests to a host
// that is not allowed. Such a run is never "passed", whatever the counters say.
func refusedLine(n int64) string {
	return fmt.Sprintf("REFUSED: %d request(s) to hosts the safety rules do not allow were stopped before sending (exit 4)", n)
}

func ms(ns int64) string { return fmt.Sprintf("%.1fms", float64(ns)/1e6) }

func printResult(w io.Writer, t *spec.Test, r *engine.Result, verbose bool, refused int64) {
	printResultD(w, t, r, verbose, refused, false)
}

// printResultD is printResult with the cluster's degraded flag: a degraded run
// never prints a pass.
func printResultD(w io.Writer, t *spec.Test, r *engine.Result, verbose bool, refused int64, degraded bool) {
	s := r.Snapshot.Total
	dur := r.Window()
	sent := s.Count - s.Dropped
	fmt.Fprintf(w, "requests %d sent (%d failed), %.0f req/s over %.1fs, iterations %d\n",
		sent, s.Failed-s.Dropped, float64(sent)/dur, dur, r.Snapshot.Iterations)
	if noRequestsSent(r) {
		fmt.Fprintln(w, "WARNING   no requests were sent: the rate and duration allow no arrival (for example a rate below one per time_unit for a short run). Nothing was measured.")
	}
	if s.Dropped > 0 {
		fmt.Fprintf(w, "WARNING   %d arrivals dropped (no free VU): the generator could not offer the planned rate; raise vu_pool or lower rate. Results understate load.\n", s.Dropped)
	}
	fmt.Fprintf(w, "response  p50=%s p90=%s p95=%s p99=%s max=%s   (from the intended start, corrected)\n",
		ms(s.Response.P50), ms(s.Response.P90), ms(s.Response.P95), ms(s.Response.P99), ms(s.Response.Max))
	fmt.Fprintf(w, "service   p50=%s p90=%s p95=%s p99=%s max=%s   (send to last byte, uncorrected)\n",
		ms(s.Service.P50), ms(s.Service.P90), ms(s.Service.P95), ms(s.Service.P99), ms(s.Service.Max))
	if len(s.Errors) > 0 {
		var ks []string
		for k, v := range s.Errors {
			ks = append(ks, fmt.Sprintf("%s=%d", k, v))
		}
		sort.Strings(ks)
		fmt.Fprintln(w, "errors   ", strings.Join(ks, " "))
		var cs []string
		for k := range r.ErrCauses {
			if s.Errors[metrics.ErrKind(k)] > 0 {
				cs = append(cs, k)
			}
		}
		sort.Strings(cs)
		for _, k := range cs {
			fmt.Fprintf(w, "cause     %s: %s\n", k, r.ErrCauses[k])
		}
	}
	// gRPC codes run 0-16 where HTTP statuses start at 100: break failed gRPC
	// calls down by code so "errors status=200" is not a dead end.
	var gs []string
	for code, n := range s.Status {
		if code > 0 && code <= 16 && n > 0 {
			gs = append(gs, fmt.Sprintf("%s(%d)=%d", grpccodes.Code(code), code, n))
		}
	}
	if len(gs) > 0 {
		sort.Strings(gs)
		fmt.Fprintln(w, "grpc status", strings.Join(gs, " "))
	}
	if refused > 0 {
		fmt.Fprintf(w, "refused   %d requests to hosts that are not allowed\n", refused)
	}
	if verbose {
		var names []string
		for k := range r.Snapshot.ByStep {
			names = append(names, k.Scenario+"/"+k.Step)
		}
		sort.Strings(names)
		for _, n := range names {
			parts := strings.SplitN(n, "/", 2)
			st := r.Snapshot.ByStep[metricsKey(parts[0], parts[1])]
			fmt.Fprintf(w, "  %-28s n=%-7d err=%-5d p95=%s\n", n, st.Count, st.Failed, ms(st.Response.P95))
		}
	}
	for _, th := range r.Thresholds {
		mark := "PASS"
		if !th.Pass {
			mark = "FAIL"
		}
		switch {
		case th.Pending:
			fmt.Fprintf(w, "PEND  %s  (pending: too early to judge)\n", thresholdText(th.Threshold))
		case th.NoData:
			fmt.Fprintf(w, "%s  %s  (no data: no matching requests)\n", mark, thresholdText(th.Threshold))
		case th.Invalid != "":
			fmt.Fprintf(w, "%s  %s  (%s)\n", mark, thresholdText(th.Threshold), th.Invalid)
		default:
			fmt.Fprintf(w, "%s  %s  (actual %.4g%s)\n", mark, thresholdText(th.Threshold), th.Actual, th.Unit)
		}
	}
	if len(r.Thresholds) == 0 {
		fmt.Fprintln(w, "no thresholds defined: the result below only reflects whether the run completed and requests were answered")
	}
	for _, g := range r.Groups {
		fmt.Fprintf(w, "group     %s/%s  n=%d failed=%d p50=%s p95=%s\n", g.Scenario, g.Group, g.Count, g.Failed, ms(g.Duration.P50), ms(g.Duration.P95))
	}
	for _, c := range r.Custom {
		switch c.Kind {
		case "counter":
			fmt.Fprintf(w, "metric    %s (counter)  n=%d sum=%.4g\n", c.Name, c.Count, c.Sum)
		case "gauge":
			fmt.Fprintf(w, "metric    %s (gauge)  n=%d last=%.4g min=%.4g max=%.4g avg=%.4g\n", c.Name, c.Count, c.Last, c.Min, c.Max, c.Mean)
		case "rate":
			fmt.Fprintf(w, "metric    %s (rate)  n=%d rate=%.4g\n", c.Name, c.Count, c.Rate)
		case "trend":
			fmt.Fprintf(w, "metric    %s (trend)  n=%d min=%.4g avg=%.4g p95=%.4g max=%.4g\n", c.Name, c.Count, c.Min, c.Mean, c.P95, c.Max)
		}
	}
	for _, n := range r.Notes {
		fmt.Fprintf(w, "note      %s\n", n)
	}
	switch {
	case refused > 0:
		fmt.Fprintln(w, refusedLine(refused))
	case degraded:
		fmt.Fprintln(w, "RESULT: failed (degraded: a worker was lost or failed, the numbers above are partial)")
	case r.Interrupted():
		fmt.Fprintln(w, interruptedLine)
	case r.State == engine.StateAborted:
		fmt.Fprintln(w, abortLine(r))
		if r.Knee != nil {
			fmt.Fprintf(w, "knee      %.0f req/s (%d VUs, %.1fs into the run)\n", r.Knee.Rate, r.Knee.VUs, r.Knee.At.Seconds())
		}
	case defaultFail(r):
		fmt.Fprintln(w, resultLine(r))
	case s.Count-s.Dropped > 0 && s.Failed-s.Dropped >= s.Count-s.Dropped:
		fmt.Fprintln(w, "RESULT: failed (every request failed)")
	case r.Passed() && hasWarnings(r):
		fmt.Fprintln(w, "RESULT: passed with warnings (see the WARNING lines: drops, network errors or no requests that no threshold covers)")
	case r.Passed():
		fmt.Fprintln(w, "RESULT: passed")
	default:
		fmt.Fprintln(w, "RESULT: failed")
	}
	// A high failure rate that no threshold judged must not hide behind a
	// passed (or any) verdict: say so on its own line. defaultFail and the
	// every-request-failed lines already say it as the RESULT.
	printHighFailWarning(w, r)
}

// printHighFailWarning adds the visible WARNING for a high failure rate no
// threshold judged, unless the RESULT line already said it (defaultFail or
// the every-request-failed case).
func printHighFailWarning(w io.Writer, r *engine.Result) {
	s := r.Snapshot.Total
	if w2 := engine.HighFailWarning(r); w2 != "" && !defaultFail(r) && !(s.Count-s.Dropped > 0 && s.Failed-s.Dropped >= s.Count-s.Dropped) {
		fmt.Fprintln(w, "WARNING  "+w2)
	}
}

func thresholdText(t spec.Threshold) string {
	return fmt.Sprintf("%s %s %s %g", t.Metric, t.Agg, t.Op, t.Value)
}

func printPlan(w io.Writer, t *spec.Test, d safety.Decision, o safety.Options) {
	p := t.Estimate()
	fmt.Fprintf(w, "target    %s (%s)\n", safety.RedactURL(t.Target.BaseURL), map[bool]string{true: "local", false: "confirmed non-local"}[d.Local])
	if t.Auth != nil {
		fmt.Fprintf(w, "auth      %s (secrets hidden)\n", t.Auth.Kind)
	}
	if tg := t.Target; tg.Retries > 0 || tg.TLS != nil {
		fmt.Fprintf(w, "options   retries=%d tls=%v (each retry is extra traffic on the target)\n", tg.Retries, tg.TLS != nil)
	}
	fmt.Fprintf(w, "caps      max-vus=%d max-rate=%.0f/s max-rps=%.0f max-time=%v", d.Effective.MaxVUs, d.Effective.MaxRate, d.Effective.MaxRPS, d.Effective.MaxRunTime)
	if len(o.RaisedCaps) > 0 {
		fmt.Fprintf(w, "  (raised: %s)", strings.Join(o.RaisedCaps, " "))
	}
	fmt.Fprintln(w)
	for _, s := range p.Scenarios {
		fmt.Fprintf(w, "scenario  %-16s %-6s %v  peak vus=%d rate=%.1f/s steps=%d\n", s.Name, s.Model, s.Length, s.PeakVUs, s.PeakRate, s.Steps)
	}
	if d.Err() == nil {
		fmt.Fprintln(w, "safety    allowed")
	}
	if p.Known {
		fmt.Fprintf(w, "estimate  %.0f requests in %v\n", p.EstRequests, p.Duration)
	} else {
		fmt.Fprintf(w, "estimate  closed workloads: request count depends on response time; run length %v\n", p.Duration)
	}
}

// cmdPlan validates and prints the plan without sending anything.
func cmdPlan(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("plan", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprint(stderr, "usage: classload plan <test.yaml> [flags]\n\nValidates the test and prints the plan. Sends nothing.\n\n")
		fs.PrintDefaults()
	}
	var sf safetyFlags
	sf.register(fs)
	file, rest := splitFile(args)
	if err := fs.Parse(rest); err != nil {
		if err == flag.ErrHelp {
			return exitOK
		}
		return exitUsage
	}
	if file == "" && fs.NArg() > 0 {
		file = fs.Arg(0)
	}
	if file == "" {
		fmt.Fprint(stderr, "classload plan: a test file is required\n\n")
		fs.Usage()
		return exitUsage
	}
	t, err := loadTest(file)
	if err != nil {
		fmt.Fprintln(stderr, "classload plan:", err)
		return exitUsage
	}
	o, err := sf.options()
	if err != nil {
		fmt.Fprintln(stderr, "classload plan:", err)
		return exitUsage
	}
	d := safety.Check(t, o)
	printPlan(stdout, t, d, o)
	if err := d.Err(); err != nil {
		fmt.Fprintln(stdout, "safety    REFUSED:", strings.Join(d.Problems, "; "))
		return exitRefused
	}
	return exitOK
}

// cmdMock starts the built-in local target.
func cmdMock(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("mock", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprint(stderr, "usage: classload mock [--listen addr] [--grpc addr]\n\nStarts the built-in local target (loopback only).\n\n")
		fs.PrintDefaults()
	}
	listen := fs.String("listen", "127.0.0.1:8787", "address to listen on (loopback only)")
	lat := fs.Duration("latency", 0, "fixed delay per request")
	jit := fs.Duration("jitter", 0, "extra random delay up to this")
	errRate := fs.Float64("error-rate", 0, "fraction of requests answered 500")
	rateLimit := fs.Float64("rate-limit", 0, "answer 429 above this many requests per second (0 means off)")
	maxUpload := fs.Int64("max-upload", 0, "cap for /upload bodies in bytes (default 1 MiB)")
	useTLS := fs.Bool("tls", false, "serve HTTPS with h2 and an in-memory certificate for localhost")
	mtls := fs.String("mtls", "", "with --tls: require | optional client certificate")
	h1 := fs.Bool("http1-only", false, "with --tls: do not offer h2")
	slowChunk := fs.Duration("slow-chunk", 0, "delay between body chunks on /slow (0 keeps the default)")
	writeDir := fs.String("mtls-write-dir", "", "with --tls: write ca.pem, client.pem and client.key (a throw-away local test PKI, mode 0600) to this directory so a test can use target.tls cert_file/key_file")
	grpcAddr := fs.String("grpc", "", "also serve the gRPC echo service (echotest.v1.Echo, server reflection on) on this address")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return exitOK
		}
		return exitUsage
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	mo := mock.Options{Latency: *lat, Jitter: *jit, ErrorRate: *errRate, RateLimitRPS: *rateLimit, MaxUploadBytes: *maxUpload, SlowBodyChunk: *slowChunk}
	if *grpcAddr != "" {
		ln, err := mock.Listen(*grpcAddr)
		if err != nil {
			fmt.Fprintln(stderr, "classload mock: --grpc:", err)
			return exitInternal
		}
		go func() {
			if err := mock.ServeGRPCListener(ctx, ln); err != nil {
				fmt.Fprintln(stderr, "classload mock: grpc:", err)
				stop()
			}
		}()
		fmt.Fprintln(stdout, "grpc echo on http://"+ln.Addr().String()+" (echotest.v1.Echo, reflection on)")
	}
	if *useTLS {
		to := mock.TLSOptions{HTTP1Only: *h1}
		switch *mtls {
		case "":
		case "require", "required":
			to.ClientAuth = mock.ClientAuthRequired
		case "optional":
			to.ClientAuth = mock.ClientAuthOptional
		default:
			fmt.Fprintln(stderr, "classload mock: --mtls must be require or optional")
			return exitUsage
		}
		var werr error
		err := mock.ServeTLS(ctx, *listen, mo, to, func(s *mock.TLSServer) {
			if *writeDir != "" {
				if werr = writeMTLSFiles(*writeDir, s.Material); werr != nil {
					stop()
					return
				}
				fmt.Fprintln(stdout, "test PKI written to", *writeDir, "(ca.pem, client.pem, client.key; throw-away, local only)")
			}
			fmt.Fprintln(stdout, "mock target on", s.URL, "(self-signed, local only; ctrl-c to stop)")
		})
		if werr != nil {
			fmt.Fprintln(stderr, "classload mock: --mtls-write-dir:", werr)
			return exitInternal
		}
		if err != nil {
			fmt.Fprintln(stderr, "classload mock:", err)
			return exitInternal
		}
		return exitOK
	}
	if *mtls != "" || *h1 || *writeDir != "" {
		fmt.Fprintln(stderr, "classload mock: --mtls, --mtls-write-dir and --http1-only need --tls")
		return exitUsage
	}
	fmt.Fprintln(stdout, "mock target on http://"+*listen+" (ctrl-c to stop)")
	if err := mock.Serve(ctx, *listen, mo); err != nil {
		fmt.Fprintln(stderr, "classload mock:", err)
		return exitInternal
	}
	return exitOK
}

// writeMTLSFiles saves the mock's throw-away CA and client pair for tests.
func writeMTLSFiles(dir string, m *mock.TLSMaterial) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	for name, data := range map[string][]byte{"ca.pem": m.CAPEM, "client.pem": m.ClientCertPEM, "client.key": m.ClientKeyPEM} {
		path := filepath.Join(dir, name)
		// Replace, never write through: an existing file would keep its old
		// mode (so a 0644 client.key stays world-readable) and a symlink would
		// send the key to wherever it points.
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return err
		}
		if _, err := f.Write(data); err != nil {
			f.Close()
			return err
		}
		if err := f.Close(); err != nil {
			return err
		}
	}
	return nil
}

func metricsKey(sc, st string) metrics.Series { return metrics.Series{Scenario: sc, Step: st} }

// hasWarnings is true when the run dropped arrivals or hit network errors and
// no threshold covers them (http_req_failed or dropped_iterations).
func hasWarnings(r *engine.Result) bool {
	s := r.Snapshot.Total
	if noRequestsSent(r) {
		return true
	}
	net := s.Errors["network"]
	if s.Dropped == 0 && net == 0 {
		return false
	}
	covers := map[string]bool{}
	for _, th := range r.Thresholds {
		covers[th.Threshold.Metric] = true
	}
	return (s.Dropped > 0 && !covers["dropped_iterations"]) || (net > 0 && !covers["http_req_failed"])
}

// rpsCapNote says so when the requests-per-second cap flattened the run, so a
// plateau at the cap is never mistaken for the target's limit.
func rpsCapNote(r *engine.Result, maxRPS float64) string {
	dur := r.Window()
	if maxRPS <= 0 || dur <= 0 {
		return ""
	}
	if float64(r.Snapshot.Total.Count-r.Snapshot.Total.Dropped)/dur < 0.9*maxRPS {
		return ""
	}
	return fmt.Sprintf("NOTE      rate limited by -max-rps (%.0f req/s): the run was held at the cap, so these numbers are not the target's limit. Raise --max-rps to measure further.\n", maxRPS)
}

// noRequestsSent reports a run that finished on its own without sending a
// single request, so a pass there says nothing about the target.
func noRequestsSent(r *engine.Result) bool {
	s := r.Snapshot.Total
	return s.Count-s.Dropped == 0 && !r.Interrupted() && r.State != engine.StateAborted
}
