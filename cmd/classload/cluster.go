package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"time"

	"github.com/lumiocraft/classload/internal/ci"
	"github.com/lumiocraft/classload/internal/cluster"
	"github.com/lumiocraft/classload/internal/engine"
	"github.com/lumiocraft/classload/internal/safety"
	"github.com/lumiocraft/classload/internal/scenario"
	"github.com/lumiocraft/classload/internal/spec"
)

// readToken takes the shared secret from a file or the environment, never
// from a flag that would show up in the process list.
func readToken(file string) (string, error) {
	if file != "" {
		b, err := os.ReadFile(file)
		if err != nil {
			return "", err
		}
		return strings.TrimSpace(string(b)), nil
	}
	for _, name := range []string{"CLASSLOAD_CLUSTER_TOKEN", "CLASSLOAD_TOKEN"} {
		if v := strings.TrimSpace(os.Getenv(name)); v != "" {
			return v, nil
		}
	}
	return "", errors.New("no token: pass --token-file or set CLASSLOAD_CLUSTER_TOKEN or CLASSLOAD_TOKEN (make one with `classload worker gen`)")
}

// cmdWorker runs `classload worker`. See docs/CLUSTER.md.
func cmdWorker(args []string, stdout, stderr io.Writer) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	return cmdWorkerCtx(ctx, args, stdout, stderr, nil)
}

func cmdWorkerCtx(ctx context.Context, args []string, stdout, stderr io.Writer, ready func(addr string)) int {
	if len(args) > 0 && args[0] == "gen" {
		return cmdWorkerGen(args[1:], stdout, stderr)
	}
	fs := flag.NewFlagSet("worker", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprint(stderr, "usage: classload worker --listen addr [flags]\n       classload worker gen --dir d [--host h]...\n\n"+
			"Runs a share of a test for a coordinator that holds the same token. This worker's own\n"+
			"flags decide what it may reach and how hard: the coordinator cannot widen them.\n\n")
		fs.PrintDefaults()
	}
	var sf safetyFlags
	sf.register(fs)
	listen := fs.String("listen", "127.0.0.1:7070", "address to listen on; beyond loopback needs --cert and --key")
	tokenFile := fs.String("token-file", "", "file holding the shared token (or set CLASSLOAD_TOKEN)")
	cert := fs.String("cert", "", "TLS certificate file")
	key := fs.String("key", "", "TLS key file")
	insecure := fs.Bool("insecure-network", false, "listen beyond loopback without TLS (the token crosses the network in clear text; closed lab networks only)")
	dataDir := fs.String("data-dir", "", "directory that feeder files are read from (relative paths only, no ..)")
	id := fs.String("id", "", "name shown in results")
	join := fs.String("join", "", "registry address of the coordinator (its --accept-workers listener) to report to")
	advertise := fs.String("advertise", "", "URL the coordinator reaches this worker at (needed with --join when listening on 0.0.0.0)")
	joinCA := fs.String("join-ca", "", "certificate that the registry presents")
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return exitOK
		}
		return exitUsage
	}
	tok, err := readToken(*tokenFile)
	if err != nil {
		fmt.Fprintln(stderr, "classload worker:", err)
		return exitUsage
	}
	o, err := sf.options()
	if err != nil {
		fmt.Fprintln(stderr, "classload worker:", err)
		return exitUsage
	}
	w := cluster.NewWorkerServer(cluster.WorkerOptions{ID: *id, Version: version, CertFile: *cert, KeyFile: *key,
		Allow: o.Allowlist, Deny: o.Deny, Caps: o.Caps, RaisedCaps: o.RaisedCaps, AllowInsecureNetwork: *insecure,
		JoinURL: *join, AdvertiseURL: *advertise, JoinCAFile: *joinCA,
		Feeders: func(t *spec.Test, index, count int) (map[string]engine.Feeder, error) {
			return shareFeeders(t, *dataDir, index, count)
		}})
	err = w.ServeReady(ctx, *listen, tok, func(a string) {
		fmt.Fprintln(stdout, "worker listening on", a, "(ctrl-c to stop)")
		if ready != nil {
			ready(a)
		}
	})
	if err != nil {
		fmt.Fprintln(stderr, "classload worker:", err)
		return exitRefused
	}
	return exitOK
}

// shareFeeders loads the feeders for one worker's share. Files come from the
// worker's own data directory, never from a path the coordinator chose, and a
// queue feeder keeps only every count-th row so no two workers use the same one.
func shareFeeders(t *spec.Test, dataDir string, index, count int) (map[string]engine.Feeder, error) {
	if len(t.Feeders) == 0 {
		return nil, nil
	}
	if dataDir == "" {
		return nil, errors.New("this test uses data files; start the worker with --data-dir")
	}
	c := *t
	c.Feeders = nil
	for _, f := range t.Feeders {
		clean := filepath.Clean(f.File)
		if filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
			return nil, fmt.Errorf("feeder %s: path %q must stay inside the worker's data directory", f.Name, f.File)
		}
		f.File = clean
		c.Feeders = append(c.Feeders, f)
	}
	c.BaseDir = dataDir
	m, err := loadFeeders(&c)
	if err != nil {
		return nil, err
	}
	for _, f := range m {
		if df, ok := f.(*scenario.DataFeeder); ok {
			if err := df.Shard(index, count); err != nil {
				return nil, err
			}
		}
	}
	return m, nil
}

func cmdWorkerGen(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("worker gen", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dir := fs.String("dir", "", "directory to write token, cert.pem and key.pem into")
	var hosts listFlag
	fs.Var(&hosts, "host", "name or IP the certificate must cover, repeatable (default 127.0.0.1, localhost)")
	if err := fs.Parse(args); err != nil || *dir == "" {
		fmt.Fprintln(stderr, "usage: classload worker gen --dir d [--host h]...")
		return exitUsage
	}
	if len(hosts) == 0 {
		hosts = listFlag{"127.0.0.1", "localhost"}
	}
	if err := os.MkdirAll(*dir, 0o700); err != nil {
		fmt.Fprintln(stderr, "classload worker gen:", err)
		return exitInternal
	}
	c, k, err := cluster.GenerateCert(*dir, hosts)
	if err != nil {
		fmt.Fprintln(stderr, "classload worker gen:", err)
		return exitInternal
	}
	tp := filepath.Join(*dir, "token")
	if err := os.WriteFile(tp, []byte(cluster.GenerateToken()+"\n"), 0o600); err != nil {
		fmt.Fprintln(stderr, "classload worker gen:", err)
		return exitInternal
	}
	fmt.Fprintf(stdout, "wrote %s, %s and %s\nCopy all three to each worker; give the coordinator the token and cert.pem (--ca).\nKeep the key and the token private.\n", tp, c, k)
	return exitOK
}

// clusterFlags are the extra flags of `classload run` that turn it into a coordinator.
type clusterFlags struct {
	workers   string
	tokenFile string
	ca        string
	accept    string
	acceptCrt string
	acceptKey string
	minJoin   int
	joinWait  time.Duration
	insecure  bool
}

func (c *clusterFlags) register(fs *flag.FlagSet) {
	fs.StringVar(&c.workers, "workers", "", "comma separated worker addresses (https://host:7070); runs the test across them")
	fs.StringVar(&c.tokenFile, "token-file", "", "file holding the shared token (or set CLASSLOAD_TOKEN)")
	fs.StringVar(&c.ca, "ca", "", "certificate the workers present (pins them)")
	fs.StringVar(&c.accept, "accept-workers", "", "listen at this address for workers that join with --join")
	fs.StringVar(&c.acceptCrt, "accept-cert", "", "TLS certificate for --accept-workers")
	fs.StringVar(&c.acceptKey, "accept-key", "", "TLS key for --accept-workers")
	fs.IntVar(&c.minJoin, "min-workers", 1, "with --accept-workers: start when this many have joined")
	fs.DurationVar(&c.joinWait, "join-wait", 2*time.Minute, "with --accept-workers: give up waiting after this long")
	fs.BoolVar(&c.insecure, "insecure-network", false, "with --accept-workers: listen beyond loopback without TLS")
}

func (c *clusterFlags) active() bool { return c.workers != "" || c.accept != "" }

// runCluster is the coordinator side of `classload run`. The caller has
// already loaded the test and passed it through safety.Check.
func runCluster(ctx context.Context, cf *clusterFlags, t *spec.Test, o safety.Options, seed int64, quiet, verbose bool, stdout, stderr io.Writer) (*cluster.Detail, int) {
	tok, err := readToken(cf.tokenFile)
	if err != nil {
		fmt.Fprintln(stderr, "classload run:", err)
		return nil, exitUsage
	}
	tty := isTTY(stderr)
	opt := cluster.Options{Token: tok, CAFile: cf.ca, YesHost: o.YesHost, Allow: o.Allowlist, Deny: o.Deny, Caps: o.Caps, RaisedCaps: o.RaisedCaps, Seed: seed}
	co, err := cluster.NewCluster(opt)
	if err != nil {
		fmt.Fprintln(stderr, "classload run:", err)
		return nil, exitUsage
	}
	var urls []string
	var reg *cluster.Registry
	if cf.accept != "" {
		reg, err = cluster.NewRegistry(tok, 0)
		if err != nil {
			fmt.Fprintln(stderr, "classload run:", err)
			return nil, exitUsage
		}
		rctx, cancel := context.WithCancel(ctx)
		defer cancel()
		errc := make(chan error, 1)
		go func() {
			errc <- reg.Serve(rctx, cf.accept, cf.acceptCrt, cf.acceptKey, cf.insecure, func(a string) {
				fmt.Fprintln(stderr, "waiting for workers to join at", a)
			})
		}()
		wctx, wcancel := context.WithTimeout(ctx, cf.joinWait)
		defer wcancel()
		type res struct {
			u   []string
			err error
		}
		rc := make(chan res, 1)
		go func() { u, e := reg.Wait(wctx, cf.minJoin); rc <- res{u, e} }()
		select {
		case e := <-errc:
			fmt.Fprintln(stderr, "classload run:", e)
			return nil, exitRefused
		case r := <-rc:
			if r.err != nil {
				fmt.Fprintln(stderr, "classload run:", r.err)
				return nil, exitFailed
			}
			urls = r.u
		}
	} else {
		for _, u := range strings.Split(cf.workers, ",") {
			if u = strings.TrimSpace(u); u != "" {
				urls = append(urls, u)
			}
		}
	}
	if verbose {
		printSharePlan(stdout, t, len(urls))
	}
	var onTick func(engine.Tick)
	if !quiet {
		onTick = func(k engine.Tick) {
			if k.State != engine.StateRunning {
				return
			}
			fmt.Fprintf(stderr, lineStart(tty)+"%4.0fs  workers=%d vus=%-4d rps=%-7.0f err=%4.1f%%  p50=%v p95=%v p99=%v"+lineEnd(tty),
				k.Elapsed.Seconds(), len(urls), k.VUs, k.RPS, k.ErrPct, k.P50.Round(time.Millisecond), k.P95.Round(time.Millisecond), k.P99.Round(time.Millisecond))
		}
	}
	det, err := co.RunDetailed(ctx, t, urls, onTick)
	if !quiet && tty {
		fmt.Fprintln(stderr)
	}
	if det == nil {
		code := exitFailed
		if err != nil && strings.Contains(err.Error(), "refused") {
			code = exitRefused
		}
		fmt.Fprintln(stderr, "classload run: "+errString(err))
		return nil, code
	}
	return det, exitOK
}

func errString(err error) string {
	if err == nil {
		return "no result"
	}
	return err.Error()
}

// printSharePlan shows what each worker will be asked to do.
func printSharePlan(w io.Writer, t *spec.Test, n int) {
	fmt.Fprintf(w, "cluster   %d workers; caps are judged on the whole plan here and on each share by its worker (its own --max-rps)\n", n)
	for i := 0; i < n; i++ {
		s, err := cluster.SplitChecked(t, i, n)
		if err != nil {
			fmt.Fprintf(w, "share     cannot split: %v\n", err)
			return
		}
		f := cluster.Figures(s)
		fmt.Fprintf(w, "share     worker %d  peak vus=%d rate=%.1f/s\n", i+1, f.PeakVUs, f.PeakRate)
	}
}

// printWorkers prints the per-worker breakdown after a cluster run.
func printWorkers(w io.Writer, det *cluster.Detail) {
	fmt.Fprintln(w, "workers")
	for _, x := range det.Workers {
		flag := ""
		if x.SkewFlag {
			flag = "  <- carried clearly more or less than its share"
		}
		fmt.Fprintf(w, "  %-34s %-8s requests=%-7d failed=%-5d avg=%.0f/s skew=%.2f clock=%+.1fms%s\n", x.URL, x.State, x.Requests, x.Failed, x.AvgRPS, x.Skew, x.OffsetMs, flag)
		if x.Error != "" {
			fmt.Fprintf(w, "    %s\n", x.Error)
		}
	}
	if det.Degraded {
		fmt.Fprintln(w, "  DEGRADED: a worker was lost or failed; the numbers cover only what it reported before that")
	}
}

// finishCluster runs the test on the cluster, prints the result and picks the exit code.
func finishCluster(ctx context.Context, cf *clusterFlags, t *spec.Test, o safety.Options, seed int64, quiet, verbose bool, summary string, stdout, stderr io.Writer) int {
	det, code := runCluster(ctx, cf, t, o, seed, quiet, verbose, stdout, stderr)
	if det == nil {
		return code
	}
	res := det.Result
	if quiet {
		fmt.Fprintln(stdout, clusterResultLine(res, det.Degraded))
	} else {
		printResultD(stdout, t, res, verbose, 0, det.Degraded)
	}
	printWorkers(stdout, det)
	if !quiet {
		fmt.Fprint(stdout, clusterRPSNote(det))
	}
	if summary != "" {
		if err := ci.WriteSummary(summary, ci.FromResult(t.Name, res)); err != nil {
			fmt.Fprintln(stderr, "classload run: summary:", err)
			return exitInternal
		}
	}
	if det.Degraded {
		fmt.Fprintln(stderr, "classload run: a worker was lost or failed: the result is partial and does not count as a pass")
		return exitFailed
	}
	if all := res.Snapshot.Total; (all.Count-all.Dropped > 0 && all.Failed-all.Dropped >= all.Count-all.Dropped) || !res.Passed() {
		return exitFailed
	}
	return exitOK
}

func clusterResultLine(r *engine.Result, degraded bool) string {
	if degraded {
		return "RESULT: failed (degraded: a worker was lost or failed)"
	}
	return resultLine(r)
}

// clusterRPSNote says so when a worker's own requests-per-second cap held its
// share down, so a plateau is never read as the target's limit. The merged
// total can then sit below what the plan asked for.
func clusterRPSNote(det *cluster.Detail) string {
	var held []string
	for _, x := range det.Workers {
		if x.CapRPS > 0 && x.AvgRPS >= 0.9*x.CapRPS {
			held = append(held, fmt.Sprintf("%s (%.0f of %.0f req/s)", x.URL, x.AvgRPS, x.CapRPS))
		}
	}
	if len(held) == 0 {
		return ""
	}
	return "NOTE      rate limited by --max-rps on " + strings.Join(held, ", ") +
		": those workers were held at their cap, so these numbers are not the target's limit. Raise --max-rps on the worker (and on the coordinator) to measure further.\n"
}
