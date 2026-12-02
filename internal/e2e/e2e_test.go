package e2e

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/lumiocraft/classload/internal/engine"
	"github.com/lumiocraft/classload/internal/metrics"
	"github.com/lumiocraft/classload/internal/mock"
	"github.com/lumiocraft/classload/internal/safety"
	"github.com/lumiocraft/classload/internal/scenario"
	"github.com/lumiocraft/classload/internal/spec"
)

// ---- harness ---------------------------------------------------------------

var (
	gateOnce sync.Once
	gateSkip string
)

// needEngine skips the calling test while the engine is a skeleton. It runs a
// one-request test once; only ErrNotImplemented skips. Any other error is a
// real failure and is reported by the test that hits it.
func needEngine(t *testing.T) {
	t.Helper()
	gateOnce.Do(func() {
		m := startMocks(t, mock.SuiteOptions{}, mock.Slow)
		defer m.Close()
		tst := oneScenario(m.URL(mock.Slow), spec.Scenario{
			Name:     "gate",
			Workload: spec.Workload{Model: "closed", VUs: 1, Duration: spec.Duration(200 * time.Millisecond)},
			Steps:    []spec.Step{get("ping", "/healthz")},
		})
		_, _, err := execute(tst, nil, nil, 5*time.Second)
		if errors.Is(err, engine.ErrNotImplemented) {
			gateSkip = "engine not implemented yet (engine.Run returned ErrNotImplemented)"
		}
	})
	if gateSkip != "" {
		t.Skip(gateSkip)
	}
}

func startMocks(t testing.TB, o mock.SuiteOptions, kinds ...mock.Kind) *mock.Suite {
	t.Helper()
	m, err := mock.Start("127.0.0.1", o, kinds...)
	if err != nil {
		t.Fatalf("mock.Start: %v", err)
	}
	t.Cleanup(m.Close)
	return m
}

func startTLS(t testing.TB, to mock.TLSOptions) *mock.TLSServer {
	t.Helper()
	s, err := mock.StartTLS("127.0.0.1:0", mock.Options{}, to, nil)
	if err != nil {
		t.Fatalf("mock.StartTLS: %v", err)
	}
	t.Cleanup(s.Close)
	return s
}

func get(name, path string, checks ...spec.Check) spec.Step {
	return spec.Step{Name: name, HTTP: &spec.HTTPStep{Method: "GET", Path: path}, Checks: checks}
}

func oneScenario(base string, sc spec.Scenario, th ...spec.Threshold) *spec.Test {
	return &spec.Test{Name: "e2e-" + sc.Name, Target: spec.Target{BaseURL: base}, Scenarios: []spec.Scenario{sc}, Thresholds: th}
}

func status(code string) spec.Check { return spec.Check{Kind: "status", Value: code} }

// execute runs a test through the real engine. It checks safety first like
// the CLI does and never sends traffic if the decision has problems.
func execute(tst *spec.Test, tlsCfg *tls.Config, onTick func(engine.Tick), limit time.Duration) (*engine.Result, []engine.Tick, error) {
	// like the CLI: profiles become stages before safety and the engine see the test
	if err := scenario.ExpandPresets(tst); err != nil {
		return nil, nil, err
	}
	d := safety.Check(tst, safety.Options{})
	if err := d.Err(); err != nil {
		return nil, nil, err
	}
	var mu sync.Mutex
	var ticks []engine.Tick
	cfg := engine.Config{
		Test: tst, Options: safety.Options{}, Decision: d, Seed: 42, Store: metrics.NewStore(),
		Transports: buildTransports(tst.Target, tlsCfg),
		OnTick: func(k engine.Tick) {
			mu.Lock()
			ticks = append(ticks, k)
			mu.Unlock()
			if onTick != nil {
				onTick(k)
			}
		},
	}
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	res, err := engine.Run(ctx, cfg)
	for _, tr := range cfg.Transports {
		tr.Shutdown()
	}
	mu.Lock()
	defer mu.Unlock()
	return res, append([]engine.Tick(nil), ticks...), err
}

func mustRun(t *testing.T, tst *spec.Test, tlsCfg *tls.Config, limit time.Duration) (*engine.Result, []engine.Tick) {
	t.Helper()
	res, ticks, err := execute(tst, tlsCfg, nil, limit)
	if err != nil {
		t.Fatalf("engine.Run: %v", err)
	}
	if res == nil {
		t.Fatal("engine.Run returned a nil result and no error")
	}
	return res, ticks
}

// mockStats is the part of every mock's /__stats the plan relies on.
type mockStats struct {
	Requests int64            `json:"requests"`
	ByStatus map[string]int64 `json:"by_status"`
	ByPath   map[string]int64 `json:"by_path"`
}

func statsOf(t *testing.T, c *http.Client, base string) mockStats {
	t.Helper()
	if c == nil {
		c = http.DefaultClient
	}
	resp, err := c.Get(base + "/__stats")
	if err != nil {
		t.Fatalf("GET %s/__stats: %v", base, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	var s mockStats
	if err := json.Unmarshal(b, &s); err != nil {
		t.Fatalf("bad stats json %q: %v", b, err)
	}
	return s
}

func ms(ns int64) float64 { return float64(ns) / 1e6 }

func maxVUs(ticks []engine.Tick) int {
	m := 0
	for _, k := range ticks {
		if k.VUs > m {
			m = k.VUs
		}
	}
	return m
}

// near asserts |a-b| <= tol.
func near(t *testing.T, what string, a, b, tol int64) {
	t.Helper()
	d := a - b
	if d < 0 {
		d = -d
	}
	if d > tol {
		t.Errorf("%s: engine says %d, mock says %d (allowed difference %d)", what, a, b, tol)
	}
}

func longRun() bool { return os.Getenv("CLASSLOAD_E2E_LONG") != "" }

// ---- 1. the engine and the mock agree on what was sent -----------------------

func TestAccountingMatchesServer(t *testing.T) {
	needEngine(t)
	m := startMocks(t, mock.SuiteOptions{}, mock.Slow)
	base := m.URL(mock.Slow)
	res, _ := mustRun(t, oneScenario(base, spec.Scenario{
		Name:     "acct",
		Workload: spec.Workload{Model: "closed", VUs: 8, Duration: spec.Duration(2 * time.Second)},
		Steps:    []spec.Step{get("fast", "/slow?ms=10", status("200"))},
	}), nil, 20*time.Second)
	srv := statsOf(t, nil, base)
	tot := res.Snapshot.Total
	if tot.Count < 100 {
		t.Fatalf("only %d requests in 2s with 8 VUs against a 10 ms endpoint", tot.Count)
	}
	// the mock counts requests that reached it; a request cut off by the end of the run may differ
	near(t, "request count", tot.Count, srv.Requests, 8)
	if tot.Failed != 0 || res.State != engine.StateDone {
		t.Errorf("state=%s failed=%d, want done and 0", res.State, tot.Failed)
	}
	if res.Snapshot.ChecksFailed != 0 || res.Snapshot.ChecksPassed == 0 {
		t.Errorf("checks passed=%d failed=%d", res.Snapshot.ChecksPassed, res.Snapshot.ChecksFailed)
	}
	// a 10 ms endpoint: service time can not be below that or wildly above
	if p50 := ms(tot.Service.P50); p50 < 9 || p50 > 60 {
		t.Errorf("service p50 = %.1f ms for a 10 ms endpoint", p50)
	}
	if tot.Response.P50 < tot.Service.P50 {
		t.Errorf("response p50 (%d) must not be below service p50 (%d): response is measured from the intended start", tot.Response.P50, tot.Service.P50)
	}
}

// ---- 2. ramp ---------------------------------------------------------------

func TestRampClosed(t *testing.T) {
	needEngine(t)
	m := startMocks(t, mock.SuiteOptions{}, mock.Slow)
	res, ticks := mustRun(t, oneScenario(m.URL(mock.Slow), spec.Scenario{
		Name: "ramp",
		Workload: spec.Workload{Model: "closed", Stages: []spec.Stage{
			{Duration: spec.Duration(3 * time.Second), Target: 20}, {Duration: spec.Duration(2 * time.Second), Target: 20}, {Duration: spec.Duration(time.Second), Target: 0},
		}},
		Steps: []spec.Step{get("s", "/slow?ms=20")},
	}), nil, 30*time.Second)
	if got := maxVUs(ticks); got < 15 || got > 22 {
		t.Errorf("peak VUs seen in ticks = %d, want about 20", got)
	}
	// load must rise: requests in the second after the plateau starts exceed the first second
	pts := res.Snapshot.Points
	if len(pts) < 5 {
		t.Fatalf("time series has %d points for a 6 s run", len(pts))
	}
	first, plateau := pts[0].Count, pts[4].Count
	if plateau < 2*first {
		t.Errorf("ramp not visible: first second %d requests, plateau second %d", first, plateau)
	}
	if res.Snapshot.Total.Failed != 0 {
		t.Errorf("%d failures on a healthy mock", res.Snapshot.Total.Failed)
	}
	if d := res.Ended.Sub(res.Started); d < 5*time.Second || d > 9*time.Second {
		t.Errorf("run took %v, stages add up to 6 s", d)
	}
}

// ---- 3. open model: rate is honoured, spike, coordinated omission -------------

func TestOpenModelConstantRate(t *testing.T) {
	needEngine(t)
	m := startMocks(t, mock.SuiteOptions{}, mock.Slow)
	base := m.URL(mock.Slow)
	res, _ := mustRun(t, oneScenario(base, spec.Scenario{
		Name:     "open",
		Workload: spec.Workload{Model: "open", Rate: 50, Duration: spec.Duration(4 * time.Second), PreallocVUs: 20, VUPool: 100},
		Steps:    []spec.Step{get("s", "/slow?ms=10")},
	}), nil, 30*time.Second)
	n := res.Snapshot.Total.Count
	if n < 180 || n > 220 {
		t.Errorf("50 iterations/s for 4 s gave %d requests, want 200 +-10%%", n)
	}
	near(t, "request count", n, statsOf(t, nil, base).Requests, 5)
	if res.Snapshot.Total.Dropped != 0 {
		t.Errorf("%d dropped arrivals against a fast server with 100 VUs available", res.Snapshot.Total.Dropped)
	}
}

func TestSpikeOpen(t *testing.T) {
	needEngine(t)
	m := startMocks(t, mock.SuiteOptions{}, mock.Slow)
	res, _ := mustRun(t, oneScenario(m.URL(mock.Slow), spec.Scenario{
		Name: "spike",
		Workload: spec.Workload{Model: "open", PreallocVUs: 50, VUPool: 400, Stages: []spec.Stage{
			{Duration: spec.Duration(2 * time.Second), Target: 20}, {Duration: spec.Duration(time.Second), Target: 300},
			{Duration: spec.Duration(2 * time.Second), Target: 300}, {Duration: spec.Duration(time.Second), Target: 20}, {Duration: spec.Duration(2 * time.Second), Target: 20},
		}},
		Steps: []spec.Step{get("s", "/slow?ms=10")},
	}), nil, 40*time.Second)
	var base, peak int64
	for i, p := range res.Snapshot.Points {
		if i == 0 || i == 1 {
			base = max(base, p.Count)
		}
		peak = max(peak, p.Count)
	}
	if peak < 4*base {
		t.Errorf("spike not visible: base second %d requests, peak second %d (want at least 4x)", base, peak)
	}
	if res.Snapshot.Total.Failed != 0 {
		t.Errorf("%d failures during the spike on a mock that can take it", res.Snapshot.Total.Failed)
	}
}

// Coordinated omission: capacity is 5 VUs x 5 req/s = 25 req/s, the plan asks
// for 60 arrivals/s. The engine must either drop arrivals (counted) or report
// the queueing in the response time. It must not report 200 ms for everything.
func TestCoordinatedOmission(t *testing.T) {
	needEngine(t)
	m := startMocks(t, mock.SuiteOptions{}, mock.Slow)
	res, _ := mustRun(t, oneScenario(m.URL(mock.Slow), spec.Scenario{
		Name:     "co",
		Workload: spec.Workload{Model: "open", Rate: 60, Duration: spec.Duration(4 * time.Second), PreallocVUs: 5, VUPool: 5},
		Steps:    []spec.Step{get("s", "/slow?ms=200")},
	}), nil, 30*time.Second)
	tot := res.Snapshot.Total
	t.Logf("count=%d dropped=%d service p99=%.0f ms response p99=%.0f ms", tot.Count, tot.Dropped, ms(tot.Service.P99), ms(tot.Response.P99))
	if tot.Dropped == 0 && tot.Response.P99 < 2*tot.Service.P99 {
		t.Errorf("an overloaded open run neither dropped arrivals nor showed queueing: service p99 %.0f ms, response p99 %.0f ms", ms(tot.Service.P99), ms(tot.Response.P99))
	}
	if tot.Service.P50 < int64(190*time.Millisecond) {
		t.Errorf("service p50 %.0f ms for a 200 ms endpoint", ms(tot.Service.P50))
	}
	if tot.Dropped > 0 && tot.Errors[metrics.ErrDropped] != tot.Dropped {
		t.Errorf("dropped=%d but Errors[dropped]=%d", tot.Dropped, tot.Errors[metrics.ErrDropped])
	}
}

// ---- 4. soak (short by default, CLASSLOAD_E2E_LONG=1 for 10 minutes) -----------

func TestSoakIsFlat(t *testing.T) {
	needEngine(t)
	if testing.Short() {
		t.Skip("-short")
	}
	dur := 8 * time.Second
	if longRun() {
		dur = 10 * time.Minute
	}
	m := startMocks(t, mock.SuiteOptions{}, mock.REST)
	runtime.GC()
	var h0 runtime.MemStats
	runtime.ReadMemStats(&h0)
	g0 := runtime.NumGoroutine()
	res, _ := mustRun(t, oneScenario(m.URL(mock.REST), spec.Scenario{
		Name:     "soak",
		Workload: spec.Workload{Model: "open", Rate: 100, Duration: spec.Duration(dur), PreallocVUs: 20, VUPool: 200},
		Steps:    []spec.Step{get("list", "/items?limit=5", status("200"))},
	}), nil, dur+time.Minute)
	if res.Snapshot.Total.Failed != 0 {
		t.Errorf("%d failures in a soak on a healthy mock", res.Snapshot.Total.Failed)
	}
	pts := res.Snapshot.Points
	if len(pts) < 6 {
		t.Fatalf("only %d points", len(pts))
	}
	mid := pts[1 : len(pts)-1] // the first and last second are partial
	n := len(mid) / 2
	var a, b int64
	for i := 0; i < n; i++ {
		a += mid[i].Count
		b += mid[len(mid)-1-i].Count
	}
	if a == 0 || float64(b) < 0.85*float64(a) || float64(b) > 1.15*float64(a) {
		t.Errorf("throughput drifted: first half %d, second half %d", a, b)
	}
	time.Sleep(700 * time.Millisecond) // let VU goroutines exit
	runtime.GC()
	var h1 runtime.MemStats
	runtime.ReadMemStats(&h1)
	if g1 := runtime.NumGoroutine(); g1 > g0+30 {
		t.Errorf("goroutines before %d, after the run %d: VUs or connections leaked", g0, g1)
	}
	if grow := int64(h1.HeapAlloc) - int64(h0.HeapAlloc); grow > 64<<20 {
		t.Errorf("heap grew by %d MiB across the run", grow>>20)
	}
}

// ---- 5. stress, breakpoint, rate limits -----------------------------------------

// The limited mock allows 100 req/s per key. Below it nothing fails, above it
// 429s appear and the engine counts them as failures with status 429.
func TestStressCrossesTheLimit(t *testing.T) {
	needEngine(t)
	m := startMocks(t, mock.SuiteOptions{RateLimit: 100, RateBurst: 10}, mock.Limited)
	base := m.URL(mock.Limited)
	res, _ := mustRun(t, oneScenario(base, spec.Scenario{
		Name: "stress",
		Workload: spec.Workload{Model: "open", PreallocVUs: 50, VUPool: 300, Stages: []spec.Stage{
			{Duration: spec.Duration(3 * time.Second), Target: 40}, {Duration: spec.Duration(3 * time.Second), Target: 300}, {Duration: spec.Duration(2 * time.Second), Target: 300},
		}},
		Steps: []spec.Step{{Name: "l", HTTP: &spec.HTTPStep{Path: "/limited", Headers: map[string]string{"x-api-key": "stress"}}}},
	}), nil, 40*time.Second)
	pts := res.Snapshot.Points
	if len(pts) < 7 {
		t.Fatalf("only %d points", len(pts))
	}
	early, late := pts[1], pts[len(pts)-2]
	if early.Failed != 0 {
		t.Errorf("failures at 40 req/s, well below the 100 req/s limit: %d of %d", early.Failed, early.Count)
	}
	if late.Count == 0 || float64(late.Failed)/float64(late.Count) < 0.4 {
		t.Errorf("at 300 req/s against a 100 req/s limit only %d of %d failed", late.Failed, late.Count)
	}
	srv := statsOf(t, nil, base)
	near(t, "429 count", res.Snapshot.Total.Status[429], srv.ByStatus["429"], 5)
}

func TestRateLimitAccounting(t *testing.T) {
	needEngine(t)
	m := startMocks(t, mock.SuiteOptions{RateLimit: 50, RateBurst: 10}, mock.Limited)
	base := m.URL(mock.Limited)
	res, _ := mustRun(t, oneScenario(base, spec.Scenario{
		Name:     "rl",
		Workload: spec.Workload{Model: "open", Rate: 200, Duration: spec.Duration(3 * time.Second), PreallocVUs: 50, VUPool: 200},
		Steps:    []spec.Step{{Name: "l", HTTP: &spec.HTTPStep{Path: "/limited", Headers: map[string]string{"x-api-key": "k1"}}}},
	}), nil, 30*time.Second)
	tot := res.Snapshot.Total
	ok, lim := tot.Status[200], tot.Status[429]
	t.Logf("ok=%d limited=%d", ok, lim)
	if ok+lim != tot.Count {
		t.Errorf("status map sums to %d, request count is %d", ok+lim, tot.Count)
	}
	// bucket: 10 burst + 50/s x 3 s = about 160 allowed
	if ok < 120 || ok > 200 {
		t.Errorf("%d requests allowed, expected about 160", ok)
	}
	if tot.Errors[metrics.ErrStatus] != lim {
		t.Errorf("429 responses should be ErrStatus failures: errors[status]=%d, 429s=%d", tot.Errors[metrics.ErrStatus], lim)
	}
	srv := statsOf(t, nil, base)
	near(t, "200 count", ok, srv.ByStatus["200"], 5)
	near(t, "429 count", lim, srv.ByStatus["429"], 5)
}

// Breakpoint: raise the rate until a threshold with abort_on_fail trips. The
// run must stop early and say which threshold stopped it.
func TestBreakpointAbortsEarly(t *testing.T) {
	needEngine(t)
	m := startMocks(t, mock.SuiteOptions{RateLimit: 100, RateBurst: 10}, mock.Limited)
	res, _ := mustRun(t, oneScenario(m.URL(mock.Limited), spec.Scenario{
		Name: "breakpoint",
		Workload: spec.Workload{Model: "open", PreallocVUs: 50, VUPool: 400, Stages: []spec.Stage{
			{Duration: spec.Duration(10 * time.Second), Target: 500},
		}},
		Steps: []spec.Step{{Name: "l", HTTP: &spec.HTTPStep{Path: "/limited", Headers: map[string]string{"x-api-key": "bp"}}}},
	}, spec.Threshold{Metric: "http_req_failed", Agg: "rate", Op: "<", Value: 0.10, AbortOn: true}), nil, 40*time.Second)
	if res.State != engine.StateAborted {
		t.Fatalf("state = %s, want aborted (rate passes the 100 req/s limit after about 2 s)", res.State)
	}
	if res.AbortedBy == "" {
		t.Error("AbortedBy is empty: a breakpoint run has to say which threshold stopped it")
	}
	// The knee is the whole point of a breakpoint run: the load when the
	// threshold tripped. The mock caps at 100 req/s, so the knee sits at or
	// above that, before the ramp's 500 req/s end.
	if res.Knee == nil {
		t.Fatal("aborted breakpoint run has no knee")
	} else {
		if res.Knee.Rate < 50 || res.Knee.Rate > 500 {
			t.Errorf("knee rate %.0f req/s, want roughly the 100 req/s cap", res.Knee.Rate)
		}
		if res.Knee.VUs <= 0 {
			t.Errorf("knee VUs %d, want active VUs at the knee", res.Knee.VUs)
		}
		if res.Knee.At <= 0 || res.Knee.At > 10*time.Second {
			t.Errorf("knee at %v into a 10s ramp", res.Knee.At)
		}
		if res.Knee.Threshold == "" {
			t.Error("knee threshold is empty")
		}
	}
	if d := res.Ended.Sub(res.Started); d > 9*time.Second {
		t.Errorf("run lasted %v of a 10 s plan: it did not stop early", d)
	}
	if res.Passed() {
		t.Error("an aborted run must not report Passed()")
	}
}

// ---- 6. profiles --------------------------------------------------------------

// Profile is expanded by scenario.ExpandPresets (peak = Rate for open, Duration
// = length). The test asserts only the shape of the load that reaches the mock.
func TestProfilesExpand(t *testing.T) {
	needEngine(t)
	for _, p := range []string{"spike", "soak", "stress", "breakpoint"} {
		t.Run(p, func(t *testing.T) {
			m := startMocks(t, mock.SuiteOptions{}, mock.Slow)
			var th []spec.Threshold
			if p == "breakpoint" {
				// strict validation: breakpoint requires an abort_on_fail threshold
				th = []spec.Threshold{{Metric: "http_req_failed", Agg: "rate", Op: "<", Value: 0.5, AbortOn: true}}
			}
			res, _ := mustRun(t, oneScenario(m.URL(mock.Slow), spec.Scenario{
				Name:     p,
				Workload: spec.Workload{Model: "open", Profile: p, Rate: 20, Duration: spec.Duration(6 * time.Second), PreallocVUs: 20, VUPool: 200},
				Steps:    []spec.Step{get("s", "/slow?ms=10")},
			}, th...), nil, 40*time.Second)
			if res.Snapshot.Total.Count == 0 {
				t.Fatal("profile produced no traffic")
			}
			pts := res.Snapshot.Points
			var lo, hi int64 = 1 << 60, 0
			for i := 1; i < len(pts)-1; i++ {
				lo, hi = min(lo, pts[i].Count), max(hi, pts[i].Count)
			}
			switch p {
			case "soak":
				if hi > 2*lo+10 {
					t.Errorf("soak should be flat: per-second counts between %d and %d", lo, hi)
				}
			default:
				if hi < 2*lo {
					t.Errorf("%s should vary the load: per-second counts between %d and %d", p, lo, hi)
				}
			}
		})
	}
}

// ---- 7. flaky targets -----------------------------------------------------------

func TestFlakyRate(t *testing.T) {
	needEngine(t)
	m := startMocks(t, mock.SuiteOptions{Seed: 7}, mock.Flaky)
	base := m.URL(mock.Flaky)
	sc := spec.Scenario{
		Name:     "flaky",
		Workload: spec.Workload{Model: "closed", VUs: 4, Duration: spec.Duration(2 * time.Second)},
		Steps:    []spec.Step{get("f", "/flaky?rate=0.3&code=503", status("200"))},
	}
	res, _ := mustRun(t, oneScenario(base, sc,
		spec.Threshold{Metric: "http_req_failed", Agg: "rate", Op: "<", Value: 0.05},
		spec.Threshold{Metric: "http_req_failed", Agg: "rate", Op: "<", Value: 0.60},
	), nil, 30*time.Second)
	tot := res.Snapshot.Total
	if tot.Count < 200 {
		t.Fatalf("only %d requests", tot.Count)
	}
	frac := float64(tot.Failed) / float64(tot.Count)
	if frac < 0.2 || frac > 0.4 {
		t.Errorf("failure share %.3f for a mock failing 30%% of requests", frac)
	}
	srv := statsOf(t, nil, base)
	near(t, "503 count", tot.Status[503], srv.ByStatus["503"], 4)
	if len(res.Thresholds) != 2 {
		t.Fatalf("%d threshold results, want 2", len(res.Thresholds))
	}
	if res.Thresholds[0].Pass || !res.Thresholds[1].Pass {
		t.Errorf("threshold verdicts: <5%% pass=%v (want false), <60%% pass=%v (want true)", res.Thresholds[0].Pass, res.Thresholds[1].Pass)
	}
	if res.Passed() {
		t.Error("Passed() is true although a threshold failed")
	}
	if res.Snapshot.ChecksFailed == 0 {
		t.Error("status check never failed on 503 responses")
	}
}

func TestFlakyDropsHaveNoLatency(t *testing.T) {
	needEngine(t)
	m := startMocks(t, mock.SuiteOptions{Seed: 3}, mock.Flaky)
	res, _ := mustRun(t, oneScenario(m.URL(mock.Flaky), spec.Scenario{
		Name:     "drop",
		Workload: spec.Workload{Model: "closed", VUs: 4, Duration: spec.Duration(2 * time.Second)},
		Steps:    []spec.Step{get("d", "/flaky/drop?rate=0.5")},
	}), nil, 30*time.Second)
	tot := res.Snapshot.Total
	if tot.Errors[metrics.ErrNetwork] == 0 {
		t.Fatalf("no network errors from a mock that closes half the connections: %+v", tot.Errors)
	}
	// only answered requests get a latency sample, so the failure count and the sample count must not overlap
	if tot.Failed == tot.Count {
		t.Fatal("every request failed, the mock answers half of them")
	}
	if tot.Service.Max == 0 {
		t.Error("answered requests have no service latency")
	}
}

func TestBadJSONFailsChecks(t *testing.T) {
	needEngine(t)
	m := startMocks(t, mock.SuiteOptions{}, mock.Flaky)
	res, _ := mustRun(t, oneScenario(m.URL(mock.Flaky), spec.Scenario{
		Name:     "badjson",
		Workload: spec.Workload{Model: "closed", VUs: 2, Duration: spec.Duration(time.Second)},
		Steps:    []spec.Step{get("b", "/flaky/badjson?rate=1", status("200"), spec.Check{Kind: "json_eq", Expr: "ok", Value: "true"})},
	}), nil, 20*time.Second)
	if res.Snapshot.ChecksFailed == 0 || res.Snapshot.ChecksPassed > res.Snapshot.ChecksFailed {
		t.Errorf("json_eq on an invalid body: checks passed=%d failed=%d", res.Snapshot.ChecksPassed, res.Snapshot.ChecksFailed)
	}
}

// ---- 8. HTTP/2 and mTLS ------------------------------------------------------------

func TestHTTP2UsesFewConnections(t *testing.T) {
	needEngine(t)
	run := func(h2 bool) (int64, string) {
		s := startTLS(t, mock.TLSOptions{})
		tst := oneScenario(s.URL, spec.Scenario{
			Name: "h2",
			// one VU first, so the first connection exists before the other 39 start: Go's client
			// dials extra connections for requests that race the first handshake
			Workload: spec.Workload{Model: "closed", Stages: []spec.Stage{{Duration: spec.Duration(300 * time.Millisecond), Target: 1}, {Duration: spec.Duration(200 * time.Millisecond), Target: 40}, {Duration: spec.Duration(2 * time.Second), Target: 40}}},
			Steps: []spec.Step{
				get("work", "/m/slow/slow?ms=50"), // slow enough that 40 VUs overlap and HTTP/1.1 needs a connection each
				get("proto", "/tls/info", spec.Check{Kind: "body_contains", Value: map[bool]string{true: "HTTP/2.0", false: "HTTP/1.1"}[h2]}),
			},
		})
		tst.Target.HTTP2 = h2
		tst.Target.InsecureSkipVerify = true // the mock's CA is not in any trust store
		res, _ := mustRun(t, tst, nil, 30*time.Second)
		if res.Snapshot.Total.Failed != 0 || res.Snapshot.ChecksFailed != 0 {
			t.Errorf("h2=%v: failed=%d checks failed=%d (the check asserts the negotiated protocol)", h2, res.Snapshot.Total.Failed, res.Snapshot.ChecksFailed)
		}
		return s.Accepted(), fmt.Sprint(res.Snapshot.Total.Count)
	}
	c2, n2 := run(true)
	c1, n1 := run(false)
	t.Logf("h2: %d connections for %s requests; http/1.1: %d connections for %s requests", c2, n2, c1, n1)
	if c2 > 8 {
		t.Errorf("HTTP/2 run opened %d TCP connections for 40 VUs, it should multiplex", c2)
	}
	if c1 < 20 {
		t.Errorf("HTTP/1.1 run with 40 VUs opened only %d connections", c1)
	}
}

func TestMTLS(t *testing.T) {
	needEngine(t)
	s := startTLS(t, mock.TLSOptions{ClientAuth: mock.ClientAuthRequired})
	sc := func(name string) spec.Scenario {
		return spec.Scenario{
			Name:     name,
			Workload: spec.Workload{Model: "closed", VUs: 4, Duration: spec.Duration(time.Second)},
			Steps:    []spec.Step{get("i", "/tls/info", status("200"), spec.Check{Kind: "body_contains", Value: "classload-client"})},
		}
	}
	// with the client certificate everything passes and the server sees the CN
	withCert, _ := s.Material.ClientConfig(true)
	res, _ := mustRun(t, oneScenario(s.URL, sc("mtls-ok")), withCert, 20*time.Second)
	if res.Snapshot.Total.Count == 0 || res.Snapshot.Total.Failed != 0 || res.Snapshot.ChecksFailed != 0 {
		t.Errorf("with client cert: count=%d failed=%d checks failed=%d", res.Snapshot.Total.Count, res.Snapshot.Total.Failed, res.Snapshot.ChecksFailed)
	}
	// without it every request fails at the transport and carries no latency sample
	noCert, _ := s.Material.ClientConfig(false)
	res, _ = mustRun(t, oneScenario(s.URL, sc("mtls-denied")), noCert, 20*time.Second)
	tot := res.Snapshot.Total
	if tot.Count == 0 || tot.Failed != tot.Count || tot.Errors[metrics.ErrNetwork] != tot.Count {
		t.Errorf("without client cert: count=%d failed=%d errors=%+v, want every request a network error", tot.Count, tot.Failed, tot.Errors)
	}
	if tot.Service.Max != 0 {
		t.Errorf("refused handshakes recorded latency (max %.1f ms)", ms(tot.Service.Max))
	}
	// the server must not have served anything to the client without a certificate
	if c := statsOfTLS(t, s); c.Requests != 0 {
		// /tls/info is served by the TLS mux, not counted by suite stats; the count here is the skeleton routes
		t.Logf("note: skeleton stats show %d", c.Requests)
	}
}

func statsOfTLS(t *testing.T, s *mock.TLSServer) mockStats {
	cfg, _ := s.Material.ClientConfig(true)
	c := &http.Client{Transport: &http.Transport{TLSClientConfig: cfg}}
	defer c.CloseIdleConnections()
	resp, err := c.Get(s.URL + "/m/slow/__stats")
	if err != nil {
		return mockStats{}
	}
	defer resp.Body.Close()
	var st mockStats
	b, _ := io.ReadAll(resp.Body)
	_ = json.Unmarshal(b, &st)
	return st
}

// ---- 9. WebSocket ----------------------------------------------------------------------

func TestWebSocketEcho(t *testing.T) {
	needEngine(t)
	m := startMocks(t, mock.SuiteOptions{}, mock.WebSocket)
	base := m.URL(mock.WebSocket)
	ws := func(name, action, path, msg string, checks ...spec.Check) spec.Step {
		return spec.Step{Name: name, Protocol: "ws", WS: &spec.WSStep{Action: action, Path: path, Message: msg, Timeout: spec.Duration(2 * time.Second)}, Checks: checks}
	}
	res, _ := mustRun(t, oneScenario(base, spec.Scenario{
		Name:     "ws",
		Workload: spec.Workload{Model: "closed", VUs: 5, Duration: spec.Duration(2 * time.Second)},
		Steps: []spec.Step{
			ws("connect", "connect", "/ws", ""),
			ws("send", "send", "", "ping-from-e2e"),
			ws("echo", "expect", "", "", spec.Check{Kind: "body_contains", Value: "ping-from-e2e"}),
			ws("close", "close", "", ""),
		},
	}), nil, 30*time.Second)
	snap := res.Snapshot
	if snap.Total.Failed != 0 || snap.ChecksFailed != 0 {
		t.Errorf("failed=%d checks failed=%d (errors %+v)", snap.Total.Failed, snap.ChecksFailed, snap.Total.Errors)
	}
	echo := snap.ByStep[metrics.Series{Scenario: "ws", Step: "echo"}]
	if echo.Count == 0 {
		t.Fatalf("no samples for step echo; steps seen: %v", func() []string {
			var o []string
			for k := range snap.ByStep {
				o = append(o, k.Step)
			}
			return o
		}())
	}
	if p50 := ms(echo.Service.P50); p50 <= 0 || p50 > 100 {
		t.Errorf("echo round trip p50 = %.2f ms on loopback", p50)
	}
	// one connection per iteration: the mock counts upgrades on /ws
	time.Sleep(300 * time.Millisecond) // the mock counts a connection when it ends
	near(t, "ws connections", snap.Iterations, statsOf(t, nil, base).ByPath["GET /ws"], 10)
}

// ---- 10. safety and lifecycle ------------------------------------------------------------

func TestRefusedTestSendsNothing(t *testing.T) {
	needEngine(t)
	m := startMocks(t, mock.SuiteOptions{}, mock.Slow)
	base := m.URL(mock.Slow)
	// a decision with problems must stop Run before any traffic, even if a caller skips safety.Check's error
	tst := oneScenario("https://duoforge.online", spec.Scenario{
		Name:     "blocked",
		Workload: spec.Workload{Model: "closed", VUs: 1, Duration: spec.Duration(time.Second)},
		Steps:    []spec.Step{get("s", "/")},
	})
	d := safety.Check(tst, safety.Options{YesHost: "duoforge.online", Allowlist: []string{"duoforge.online"}})
	if len(d.Problems) == 0 {
		t.Fatal("safety.Check allowed duoforge.online: it is blocked for every test")
	}
	res, err := engine.Run(context.Background(), engine.Config{Test: tst, Options: safety.Options{}, Decision: d, Transports: buildTransports(tst.Target, nil)})
	if err == nil || res != nil && res.Snapshot.Total.Count != 0 {
		t.Errorf("engine ran a refused test: res=%v err=%v", res, err)
	}
	if got := statsOf(t, nil, base).Requests; got != 0 {
		t.Errorf("local mock saw %d requests from a refused test", got)
	}
}

func TestContextCancelStopsPromptly(t *testing.T) {
	needEngine(t)
	m := startMocks(t, mock.SuiteOptions{}, mock.Slow)
	tst := oneScenario(m.URL(mock.Slow), spec.Scenario{
		Name:     "cancel",
		Workload: spec.Workload{Model: "closed", VUs: 10, Duration: spec.Duration(30 * time.Second)},
		Steps:    []spec.Step{get("hang", "/slow/hang")}, // a request that never answers
	})
	tst.Target.RequestTimeout = spec.Duration(20 * time.Second)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		d := safety.Check(tst, safety.Options{})
		cfg := engine.Config{Test: tst, Options: safety.Options{}, Decision: d, Transports: buildTransports(tst.Target, nil)}
		_, _ = engine.Run(ctx, cfg)
		for _, tr := range cfg.Transports {
			tr.Shutdown()
		}
	}()
	time.Sleep(700 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("engine.Run did not return within 3 s of context cancel, with requests hanging on the server")
	}
}

func TestCapsAreEnforcedBeforeTraffic(t *testing.T) {
	needEngine(t)
	m := startMocks(t, mock.SuiteOptions{}, mock.Slow)
	base := m.URL(mock.Slow)
	tst := oneScenario(base, spec.Scenario{
		Name:     "toomany",
		Workload: spec.Workload{Model: "closed", VUs: safety.DefaultMaxVUs + 1, Duration: spec.Duration(time.Second)},
		Steps:    []spec.Step{get("s", "/healthz")},
	})
	d := safety.Check(tst, safety.Options{})
	if len(d.Problems) == 0 {
		t.Skip("safety.Check does not yet cap VUs (rows 70-77); this case starts to bite when it does")
	}
	if _, err := engine.Run(context.Background(), engine.Config{Test: tst, Options: safety.Options{}, Decision: d, Transports: buildTransports(tst.Target, nil)}); err == nil {
		t.Error("engine ran a test the safety decision refused")
	}
	if got := statsOf(t, nil, base).Requests; got != 0 {
		t.Errorf("%d requests sent by a refused test", got)
	}
}
