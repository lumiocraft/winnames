package cluster

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/lumiocraft/classload/internal/engine"
	"github.com/lumiocraft/classload/internal/metrics"
	"github.com/lumiocraft/classload/internal/safety"
	"github.com/lumiocraft/classload/internal/spec"
)

// Options configures a Cluster.
type Options struct {
	Token   string
	CAFile  string // pin the workers' certificate; empty uses the system roots
	YesHost string // the host the user typed with --yes, forwarded to every worker
	// Safety rules applied here before any worker is contacted. Workers apply
	// their own as well.
	Allow      []string
	Deny       []string
	Caps       safety.Caps
	RaisedCaps []string
	// StartDelay is how far ahead of now the common start time is set. Default 3 s.
	StartDelay time.Duration
	// PollEvery defaults to 1 s. LostAfter is how long a silent worker is
	// retried before it is given up on. Default 10 s.
	PollEvery time.Duration
	LostAfter time.Duration
	Seed      int64
	// OnWorkers, when set, is called after every poll with the live
	// per-worker breakdown (the dashboard reads it). It must not block.
	OnWorkers func([]WorkerResult)
	// OnSnapshot, when set, receives the merged snapshot after every poll,
	// just before the tick for that poll. It must not block.
	OnSnapshot func(metrics.Snapshot)
	Client     *http.Client // tests only
}

// Cluster implements Coordinator.
type Cluster struct {
	opt    Options
	client *http.Client
}

var _ Coordinator = (*Cluster)(nil)
var _ Worker = (*WorkerServer)(nil)

func NewCluster(opt Options) (*Cluster, error) {
	if len(opt.Token) < 16 {
		return nil, errors.New("the token must be at least 16 characters")
	}
	if opt.StartDelay <= 0 {
		opt.StartDelay = 3 * time.Second
	}
	if opt.PollEvery <= 0 {
		opt.PollEvery = time.Second
	}
	if opt.LostAfter <= 0 {
		opt.LostAfter = 10 * time.Second
	}
	c := &Cluster{opt: opt, client: opt.Client}
	if c.client == nil {
		tc, err := clientTLS(opt.CAFile)
		if err != nil {
			return nil, err
		}
		c.client = &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{TLSClientConfig: tc}}
	}
	return c, nil
}

// WorkerResult is what one worker contributed.
type WorkerResult struct {
	URL      string  `json:"url"`
	ID       string  `json:"id"`
	State    string  `json:"state"`
	Error    string  `json:"error,omitempty"`
	Requests int64   `json:"requests"`
	Failed   int64   `json:"failed"`
	AvgRPS   float64 `json:"avg_rps"`
	OffsetMs float64 `json:"clock_offset_ms"`
	// Skew is requests per unit of assigned load, relative to the median
	// worker. 1.0 means it carried exactly its part.
	Skew float64 `json:"skew"`
	// SkewFlag is set when the worker carried clearly more or less than its
	// share (outside 0.7 to 1.3 once the cluster has sent 100 requests per
	// worker), which usually means a slow machine, a saturated network link
	// or an uneven split.
	SkewFlag bool `json:"skew_flag,omitempty"`
	// Live figures from the worker's latest tick.
	VUs int     `json:"vus"`
	RPS float64 `json:"rps"`
	P95 float64 `json:"p95_ms"`
	Err float64 `json:"err_pct"`
	// Generator self-monitoring from the worker's latest tick (engine.Tick
	// already carries them over the wire). GenCPU is -1 when unknown.
	GenCPU         float64 `json:"gen_cpu"`
	GenRSSMB       float64 `json:"gen_rss_mb"`
	GenFDs         int     `json:"gen_fds"`
	GenGoroutines  int     `json:"gen_goroutines"`
	Saturated      bool    `json:"saturated,omitempty"`
	SaturateReason string  `json:"saturate_reason,omitempty"`
	// CapRPS is the worker's own --max-rps, which holds its share of the load
	// down whatever the coordinator asks for.
	CapRPS float64 `json:"cap_rps,omitempty"`
}

// weight is how much load a worker's share asked for, so an uneven split
// (4 users on one worker, 3 on the others) is not read as skew.
func (p *peer) weight() float64 {
	if p.test == nil {
		return 1
	}
	f := Figures(p.test)
	if f.PeakRate > 0 {
		return f.PeakRate
	}
	if f.PeakVUs > 0 {
		return float64(f.PeakVUs)
	}
	return 1
}

func buildWorkers(peers []*peer, secs float64) ([]WorkerResult, bool) {
	var total int64
	ratios := make([]float64, len(peers))
	for i, p := range peers {
		total += p.export.Total.Count
		ratios[i] = float64(p.export.Total.Count) / p.weight()
	}
	sorted := append([]float64(nil), ratios...)
	sort.Float64s(sorted)
	median := sorted[len(sorted)/2]
	if len(sorted)%2 == 0 {
		median = (sorted[len(sorted)/2-1] + sorted[len(sorted)/2]) / 2
	}
	degraded := false
	out := make([]WorkerResult, 0, len(peers))
	for i, p := range peers {
		wr := WorkerResult{URL: p.url, ID: p.info.ID, State: p.state, Error: p.err, Requests: p.export.Total.Count, Failed: p.export.Total.Failed,
			OffsetMs: float64(p.offset) / 1e6, CapRPS: p.info.MaxRPS, VUs: p.tick.VUs, RPS: p.tick.RPS, P95: float64(p.tick.P95) / 1e6, Err: p.tick.ErrPct,
			GenCPU: p.tick.GenCPU, GenRSSMB: p.tick.GenRSSMB, GenFDs: p.tick.GenFDs, GenGoroutines: p.tick.GenGoroutines,
			Saturated: p.tick.Saturated, SaturateReason: p.tick.SaturateReason}
		if secs > 0 {
			wr.AvgRPS = float64(wr.Requests) / secs
		}
		if median > 0 {
			wr.Skew = ratios[i] / median
			wr.SkewFlag = p.state != StateLost && p.state != StateError && len(peers) > 1 && total >= 100*int64(len(peers)) && (wr.Skew < 0.7 || wr.Skew > 1.3)
		}
		if p.state == StateLost || p.state == StateError {
			degraded = true
		}
		out = append(out, wr)
	}
	return out, degraded
}

// Detail is a run's result plus the cluster-specific facts.
type Detail struct {
	Result   *engine.Result
	Workers  []WorkerResult
	Degraded bool // a worker was lost or failed; the numbers cover only what it reported
}

type peer struct {
	url    string
	test   *spec.Test
	info   Info
	offset time.Duration
	state  string
	err    string
	export metrics.Export
	tick   engine.Tick
	lastOK time.Time
}

func finished(s string) bool {
	return s == StateDone || s == StateStopped || s == StateError || s == StateLost
}

func (c *Cluster) call(ctx context.Context, method, url string, body, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.opt.Token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 128<<20))
	if resp.StatusCode >= 300 {
		var e struct{ Error string }
		json.Unmarshal(data, &e)
		if e.Error == "" {
			e.Error = resp.Status
		}
		return errors.New(e.Error)
	}
	if out != nil {
		return json.Unmarshal(data, out)
	}
	return nil
}

// measure reads a worker's clock over several round trips and trusts the
// steadyTick returns the tick to publish and the new "last full window" tick.
// A diff over a fraction of a poll interval is lumpy (workers flush in
// batches), so a rate from it can read several times the sustained one: a
// short window carries the last full-window rates and percentiles instead.
func steadyTick(short bool, tk, last engine.Tick) (engine.Tick, engine.Tick) {
	if !short {
		return tk, tk
	}
	tk.RPS, tk.ErrPct, tk.P50, tk.P95, tk.P99, tk.P999, tk.P95Service = last.RPS, last.ErrPct, last.P50, last.P95, last.P99, last.P999, last.P95Service
	return tk, last
}

// minTickWindow is the shortest poll window whose diff is used for rates and
// percentiles in a live tick.
const minTickWindow = 0.5

// schemeHint adds a pointer when an https:// worker URL met a plain-HTTP server.
func schemeHint(url string, err error) error {
	if strings.HasPrefix(url, "https://") && err != nil &&
		(strings.Contains(err.Error(), "server gave HTTP response to HTTPS client") || strings.Contains(err.Error(), "first record does not look like a TLS handshake")) {
		return fmt.Errorf("%w (this worker answers plain HTTP: use http:// for a loopback worker, or start it with TLS)", err)
	}
	return err
}

// quickest one: offset = worker clock minus coordinator clock.
func (c *Cluster) measure(ctx context.Context, p *peer) error {
	best := time.Duration(1<<62 - 1)
	for i := 0; i < 5; i++ {
		t0 := time.Now()
		var in Info
		if err := c.call(ctx, "GET", p.url+"/v1/info", nil, &in); err != nil {
			return schemeHint(p.url, err)
		}
		t1 := time.Now()
		if rtt := t1.Sub(t0); rtt < best {
			best, p.info = rtt, in
			p.offset = time.Unix(0, in.Now).Sub(t0.Add(rtt / 2))
		}
	}
	if p.info.Protocol != ProtocolVersion {
		return fmt.Errorf("speaks protocol %d, this coordinator speaks %d", p.info.Protocol, ProtocolVersion)
	}
	return nil
}

func newRunID() string {
	b := make([]byte, 8)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// Run implements Coordinator.
func (c *Cluster) Run(ctx context.Context, t *spec.Test, workers []string, onTick func(engine.Tick)) (*engine.Result, error) {
	d, err := c.RunDetailed(ctx, t, workers, onTick)
	if d == nil {
		return nil, err
	}
	return d.Result, err
}

// RunDetailed starts the test on every worker at one moment and merges what
// they report. All workers start or none does. A worker that goes silent is
// dropped after LostAfter and the run continues, marked degraded. Cancelling
// ctx stops every worker; the partial result is returned with ctx's error.
func (c *Cluster) RunDetailed(ctx context.Context, t *spec.Test, workers []string, onTick func(engine.Tick)) (*Detail, error) {
	if len(workers) == 0 {
		return nil, errors.New("no workers")
	}
	seen := map[string]bool{}
	for _, w := range workers {
		w = strings.TrimRight(w, "/")
		if seen[w] {
			return nil, fmt.Errorf("worker %s is listed twice", w)
		}
		seen[w] = true
		if err := checkWorkerURL(w); err != nil {
			return nil, err
		}
	}
	o := safety.Options{YesHost: c.opt.YesHost, Allowlist: c.opt.Allow, Deny: c.opt.Deny, Caps: c.opt.Caps, RaisedCaps: c.opt.RaisedCaps}
	dec := safety.Check(t, o)
	if err := dec.Err(); err != nil {
		return nil, err
	}
	if t.Auth != nil {
		if lit := t.Auth.LiteralSecretFields(); len(lit) > 0 {
			return nil, fmt.Errorf("auth.%s holds a literal secret: it would travel to the workers. Use ${NAME} placeholders (set the variable on each worker); nothing was sent", strings.Join(lit, ", auth."))
		}
	}
	n := len(workers)
	peers := make([]*peer, n)
	for i, w := range workers {
		share, err := SplitChecked(t, i, n)
		if err != nil {
			return nil, err
		}
		peers[i] = &peer{url: strings.TrimRight(w, "/"), test: share, state: StatePending}
	}
	runID := newRunID()

	var wg sync.WaitGroup
	errs := make([]error, n)
	// 1. meet each worker and read its clock
	for i, p := range peers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := c.measure(ctx, p); err != nil {
				errs[i] = fmt.Errorf("worker %s: %w", p.url, err)
			} else if p.info.Busy {
				errs[i] = fmt.Errorf("worker %s is busy with another test", p.url)
			}
		}()
	}
	wg.Wait()
	if err := firstErr(errs); err != nil {
		return nil, err
	}
	// 2. start all together, or not at all
	startAt := time.Now().Add(c.opt.StartDelay)
	started := time.Now()
	for i, p := range peers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req := RunRequest{RunID: runID, Test: *p.test, YesHost: c.opt.YesHost, Seed: c.opt.Seed, Index: i, Count: n,
				StartAt: startAt.Add(p.offset).UnixNano()}
			if err := c.call(ctx, "POST", p.url+"/v1/run", req, nil); err != nil {
				errs[i] = fmt.Errorf("worker %s: %w", p.url, err)
			}
		}()
	}
	wg.Wait()
	if err := firstErr(errs); err != nil {
		c.stopAll(peers, runID)
		return nil, err
	}
	now := time.Now()
	for _, p := range peers {
		p.lastOK = now
	}

	// 3. poll, merge, judge
	var (
		mu       sync.Mutex
		prev     metrics.HistData
		prevSvc  metrics.HistData
		last     engine.Tick
		prevN    int64
		prevFail int64
		prevAt   = startAt
		prevEnd  time.Time
		stopping bool
		aborted  string
		merged   metrics.Export
	)
	tick := time.NewTicker(c.opt.PollEvery)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			if !stopping {
				stopping = true
				c.stopAll(peers, runID)
			}
		case <-tick.C:
		}
		for _, p := range peers {
			if finished(p.state) {
				continue
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				pctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				var st Status
				err := c.call(pctx, "GET", p.url+"/v1/run/"+runID, nil, &st)
				mu.Lock()
				defer mu.Unlock()
				if err != nil {
					if time.Since(p.lastOK) > c.opt.LostAfter {
						p.state, p.err = StateLost, "no answer: "+err.Error()
					}
					return
				}
				p.lastOK = time.Now()
				p.state, p.err, p.export, p.tick = st.State, st.Error, st.Export, st.Tick
			}()
		}
		wg.Wait()

		exports := make([]metrics.Export, 0, n)
		all := true
		for _, p := range peers {
			exports = append(exports, p.export)
			if !finished(p.state) {
				all = false
			}
		}
		merged = metrics.Merge(exports...)
		elapsed := time.Since(startAt)
		if elapsed < 0 {
			elapsed = 0
		}
		if c.opt.OnWorkers != nil {
			ws, _ := buildWorkers(peers, elapsed.Seconds())
			c.opt.OnWorkers(ws)
		}
		if c.opt.OnSnapshot != nil {
			c.opt.OnSnapshot(merged.Snapshot())
		}
		if onTick != nil && elapsed > 0 {
			dt := tickDt(prevAt, time.Now(), prevEnd, merged.LastEnd)
			short := dt < minTickWindow
			diff := merged.Total.Response.Sub(prev)
			tk := engine.Tick{T: time.Now(), Elapsed: elapsed, State: engine.StateRunning, VUs: merged.VUs,
				Total: merged.Total.Count, Dropped: merged.Total.Dropped}
			if dc := merged.Total.Count - prevN; dt > 0 && dc >= 0 {
				tk.RPS = float64(dc) / dt
				if dc > 0 {
					tk.ErrPct = 100 * float64(merged.Total.Failed-prevFail) / float64(dc)
				}
			}
			dd := diff.Dist()
			tk.P50, tk.P95, tk.P99 = time.Duration(dd.P50), time.Duration(dd.P95), time.Duration(dd.P99)
			tk.P999 = time.Duration(dd.P999)
			tk.P95Service = time.Duration(merged.Total.Service.Sub(prevSvc).Dist().P95)
			tk, last = steadyTick(short, tk, last)
			if all {
				tk.State = engine.StateDone
			}
			onTick(tk)
		}
		if time.Since(prevAt).Seconds() >= minTickWindow || all || prevN == 0 {
			// A short window keeps the old baseline, so the next diff spans
			// the extra time instead of a sliver.
			prev, prevN, prevFail, prevAt = merged.Total.Response, merged.Total.Count, merged.Total.Failed, time.Now()
			prevSvc = merged.Total.Service
			prevEnd = merged.LastEnd
		}

		// thresholds that may abort the run, judged on the merged data
		if !stopping && !all && aborted == "" && merged.Total.Count >= 20 {
			for _, r := range Evaluate(t.Thresholds, merged.Snapshot(), elapsed) {
				if r.Threshold.AbortOn && !r.Pass && !strings.HasPrefix(r.Unit, "invalid") {
					aborted = fmt.Sprintf("%s %s %s %v (was %.4g%s)", r.Threshold.Metric, r.Threshold.Agg, r.Threshold.Op, r.Threshold.Value, r.Actual, r.Unit)
					stopping = true
					c.stopAll(peers, runID)
					break
				}
			}
		}
		if all {
			break
		}
	}

	snap := merged.Snapshot()
	clean := aborted == "" && ctx.Err() == nil
	for _, p := range peers {
		if p.state == StateLost || p.state == StateError {
			clean = false
		}
	}
	win := runWindow(t, coveredSeconds(merged.Points), clean)
	res := &engine.Result{State: engine.StateDone, Started: started, Ended: time.Now(), Snapshot: snap,
		Thresholds: Evaluate(t.Thresholds, snap, win)}
	if !snap.Started.IsZero() && len(merged.Points) > 0 {
		// The run window is what the workers measured, not the coordinator's own
		// clock, which also counts the start lead and the final polls. req/s
		// divides by this.
		res.Started = snap.Started
		res.Ended = snap.Started.Add(win)
	}
	det := &Detail{Result: res}
	if aborted != "" {
		res.State, res.AbortedBy = engine.StateAborted, aborted
	} else if ctx.Err() != nil {
		res.State = engine.StateAborted
	}
	det.Workers, det.Degraded = buildWorkers(peers, win.Seconds())
	if det.Degraded && aborted == "" && ctx.Err() == nil {
		// still "done", but the caller should treat the numbers as partial
	}
	return det, ctx.Err()
}

func firstErr(errs []error) error {
	for _, e := range errs {
		if e != nil {
			return e
		}
	}
	return nil
}

func hostNoPort(h string) string {
	if i := strings.IndexByte(h, '/'); i >= 0 {
		h = h[:i]
	}
	if strings.HasPrefix(h, "[") {
		if j := strings.IndexByte(h, ']'); j > 0 {
			return h[1:j]
		}
	}
	if i := strings.LastIndexByte(h, ':'); i >= 0 && !strings.Contains(h[:i], ":") {
		return h[:i]
	}
	return h
}

func (c *Cluster) stopAll(peers []*peer, runID string) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	for _, p := range peers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c.call(ctx, "POST", p.url+"/v1/run/"+runID+"/stop", nil, nil)
		}()
	}
	wg.Wait()
}

// runWindow is how long the load ran, for req/s. The merged per-second points
// also hold the second the load started in and the one it ended in, so they
// overstate a short run by a second or two. A run that finished normally ran
// for the length the plan asked for; any other run (stopped, aborted, a lost
// worker, or a plan with no fixed length) uses the points as they are.
// coveredSeconds is how many seconds of run the merged points reach. A folded
// cell is one point for many seconds, so counting points would shorten the
// window of a long run and inflate every per-second rate.
func coveredSeconds(pts []metrics.PointExport) int {
	var end int64
	for _, p := range pts {
		span := p.Span
		if span < 1 {
			span = 1
		}
		if e := p.Second + span; e > end {
			end = e
		}
	}
	return int(end)
}

func runWindow(t *spec.Test, points int, clean bool) time.Duration {
	pts := time.Duration(points) * time.Second
	if !clean {
		return pts
	}
	plan := t.Estimate().Duration
	if plan > 0 && plan <= pts {
		return plan
	}
	return pts
}

// tickDt is the window a poll's count delta covers. The wall time between
// polls can lag the data when a worker's export arrives a poll late: 1.6s of
// traffic divided by a 1s wall window showed 22.5k rps for a 14k run. Prefer
// the data clock - how much further the merged samples reach since the last
// poll - and fall back to wall time when it is unavailable or disagrees
// badly (a worker with a skewed clock must not stretch the window).
func tickDt(prevAt, now, prevEnd, lastEnd time.Time) float64 {
	dt := now.Sub(prevAt).Seconds()
	if dt <= 0 {
		dt = 1
	}
	if prevEnd.IsZero() || lastEnd.IsZero() {
		return dt
	}
	if dd := lastEnd.Sub(prevEnd).Seconds(); dd > 0 && dd < 4*dt {
		return dd
	}
	return dt
}
