package cluster

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/lumiocraft/classload/internal/engine"
	"github.com/lumiocraft/classload/internal/metrics"
	"github.com/lumiocraft/classload/internal/safety"
	"github.com/lumiocraft/classload/internal/spec"
)

func TestApportionAndSplit(t *testing.T) {
	for _, c := range [][2]int{{10, 3}, {7, 2}, {3, 3}, {100, 7}, {0, 4}} {
		sum := 0
		for _, v := range Apportion(c[0], c[1]) {
			sum += v
		}
		if sum != c[0] {
			t.Fatalf("%v sums to %d", c, sum)
		}
	}
	test := &spec.Test{Scenarios: []spec.Scenario{
		{Name: "a", Workload: spec.Workload{Model: "closed", VUs: 10, Duration: spec.Duration(time.Minute)}},
		{Name: "b", Workload: spec.Workload{Model: "open", Rate: 90, PreallocVUs: 10, VUPool: 31, Duration: spec.Duration(time.Minute)}},
		{Name: "c", Workload: spec.Workload{Model: "closed", Stages: []spec.Stage{{Duration: spec.Duration(time.Minute), Target: 20}, {Duration: spec.Duration(time.Minute), Target: 0}}}},
	}, Thresholds: []spec.Threshold{{Metric: "http_reqs"}}}
	var vus, maxvus, pre, stage int
	var rate float64
	for i := 0; i < 3; i++ {
		s, err := SplitChecked(test, i, 3)
		if err != nil {
			t.Fatal(err)
		}
		if len(s.Thresholds) != 0 || s.Vars[VarWorkerIndex] == "" || s.Vars[VarWorkerCount] != "3" {
			t.Fatalf("%+v", s)
		}
		vus += s.Scenarios[0].Workload.VUs
		rate += s.Scenarios[1].Workload.Rate
		maxvus += s.Scenarios[1].Workload.VUPool
		pre += s.Scenarios[1].Workload.PreallocVUs
		stage += int(s.Scenarios[2].Workload.Stages[0].Target)
	}
	if vus != 10 || rate < 89.999 || rate > 90.001 || maxvus != 31 || pre != 10 || stage != 20 {
		t.Fatalf("vus=%d rate=%v max=%d pre=%d stage=%d", vus, rate, maxvus, pre, stage)
	}
	if len(test.Thresholds) != 1 || test.Scenarios[0].Workload.VUs != 10 {
		t.Fatal("split changed the original")
	}
	if _, err := SplitChecked(&spec.Test{Scenarios: []spec.Scenario{{Name: "p", Workload: spec.Workload{Model: "closed", Profile: "spike"}}}}, 0, 2); err == nil {
		t.Fatal("unexpanded profile accepted")
	}
	if _, err := SplitChecked(&spec.Test{Scenarios: []spec.Scenario{{Name: "x", Workload: spec.Workload{Model: "closed", VUs: 2, Duration: spec.Duration(time.Second)}}}}, 0, 3); err == nil {
		t.Fatal("2 users on 3 workers accepted")
	}
	if got := Split(test, 0, 3); got.Scenarios[0].Workload.VUs != 4 {
		t.Fatal("Split")
	}
}

func TestFigures(t *testing.T) {
	f := Figures(&spec.Test{Scenarios: []spec.Scenario{
		{Workload: spec.Workload{Model: "closed", VUs: 50, Duration: spec.Duration(time.Minute)}},
		{Workload: spec.Workload{Model: "open", Rate: 600, TimeUnit: spec.Duration(time.Minute), VUPool: 40, Stages: []spec.Stage{{Duration: spec.Duration(30 * time.Second), Target: 1200}, {Duration: spec.Duration(time.Minute), Target: 0}}},
			Steps: []spec.Step{{}, {}}},
	}})
	if f.PeakVUs != 90 || f.PeakRate != 20 || f.PeakRPS != 40 || f.RunTime != 90*time.Second || f.Unknown {
		t.Fatalf("%+v", f)
	}
}

func TestEvaluateThresholds(t *testing.T) {
	s := metrics.NewStore()
	t0 := time.Now()
	for i := 0; i < 100; i++ {
		smp := metrics.Sample{Scenario: "s", Step: "x", Intended: t0, Start: t0, End: t0.Add(time.Duration(10+i) * time.Millisecond), Status: 200}
		if i < 5 {
			smp.Err, smp.Status = metrics.ErrStatus, 500
		}
		s.Record(smp)
	}
	s.Iteration("s", true)
	got := Evaluate([]spec.Threshold{
		{Metric: "http_req_duration", Agg: "p95", Op: "<", Value: 200},
		{Metric: "http_req_duration", Agg: "p95", Op: "<", Value: 50},
		{Metric: "http_req_failed", Agg: "rate", Op: "<", Value: 0.1},
		{Metric: "http_req_failed", Agg: "rate", Op: "<", Value: 0.01, Scenario: "s", Step: "x"},
		{Metric: "http_reqs", Agg: "rate", Op: ">=", Value: 10},
		{Metric: "http_reqs", Agg: "count", Op: "==", Value: 1},
		{Metric: "nope", Agg: "x", Op: "<", Value: 1},
		{Metric: "http_req_duration", Agg: "p95", Op: "<", Value: 1, Scenario: "missing"},
	}, s.Snapshot(), 5*time.Second)
	want := []bool{true, false, true, false, true, false, false, false}
	for i, w := range want {
		if got[i].Pass != w {
			t.Errorf("threshold %d: pass=%v want %v (%v %s)", i, got[i].Pass, w, got[i].Actual, got[i].Unit)
		}
	}
	if !strings.HasPrefix(got[6].Unit, "invalid") || !strings.HasPrefix(got[5].Unit, "invalid") {
		t.Error("bad thresholds must be reported invalid, not silently pass")
	}
}

func TestWorkerStartRules(t *testing.T) {
	if err := NewWorkerServer(WorkerOptions{}).ServeReady(context.Background(), "127.0.0.1:0", "short", nil); err == nil {
		t.Error("short token accepted")
	}
	if err := NewWorkerServer(WorkerOptions{}).ServeReady(context.Background(), "0.0.0.0:0", tok, nil); err == nil || !strings.Contains(err.Error(), "without TLS") {
		t.Errorf("open bind without TLS: %v", err)
	}
	if err := NewWorkerServer(WorkerOptions{CertFile: "x"}).ServeReady(context.Background(), "127.0.0.1:0", tok, nil); err == nil {
		t.Error("cert without key accepted")
	}
	ctx, cancel := context.WithCancel(context.Background())
	ready := make(chan string, 1)
	go NewWorkerServer(WorkerOptions{AllowInsecureNetwork: true}).ServeReady(ctx, "0.0.0.0:0", tok, func(a string) { ready <- a })
	select {
	case <-ready:
	case <-time.After(3 * time.Second):
		t.Error("explicit insecure flag did not allow the bind")
	}
	cancel()
	if _, err := NewCluster(Options{Token: "x"}); err == nil {
		t.Error("short token accepted")
	}
	c := cluster(t, nil)
	if _, err := c.RunDetailed(context.Background(), testPlan("http://127.0.0.1:1", 2, time.Second), []string{"http://192.168.1.5:7070"}, nil); err == nil || !strings.Contains(err.Error(), "clear text") {
		t.Errorf("clear-text worker on the network: %v", err)
	}
	if _, err := c.RunDetailed(context.Background(), testPlan("http://127.0.0.1:1", 2, time.Second), []string{"http://127.0.0.1:1", "http://127.0.0.1:1/"}, nil); err == nil {
		t.Error("duplicate worker accepted")
	}
}

func TestAuth(t *testing.T) {
	w := NewWorkerServer(WorkerOptions{})
	w.SetToken(tok)
	s := httptest.NewServer(w.Handler())
	defer s.Close()
	for _, h := range []string{"", "Bearer wrong", "Bearer " + tok + "x", tok} {
		r, _ := http.NewRequest("GET", s.URL+"/v1/info", nil)
		if h != "" {
			r.Header.Set("Authorization", h)
		}
		resp, err := http.DefaultClient.Do(r)
		if err != nil || resp.StatusCode != 401 {
			t.Fatalf("header %q: %v %v", h, resp, err)
		}
	}
	r, _ := http.NewRequest("GET", s.URL+"/v1/info", nil)
	r.Header.Set("Authorization", "Bearer "+tok)
	if resp, _ := http.DefaultClient.Do(r); resp.StatusCode != 200 {
		t.Fatal("good token refused")
	}
	// a worker with no token set refuses everything
	w2 := NewWorkerServer(WorkerOptions{})
	s2 := httptest.NewServer(w2.Handler())
	defer s2.Close()
	r, _ = http.NewRequest("GET", s2.URL+"/v1/info", nil)
	r.Header.Set("Authorization", "Bearer ")
	if resp, _ := http.DefaultClient.Do(r); resp.StatusCode != 401 {
		t.Fatal("empty token accepted")
	}
}

func TestCheckCaps(t *testing.T) {
	c := safety.Caps{MaxVUs: 10, MaxRate: 100, MaxRPS: 200, MaxRunTime: time.Minute}
	mk := func(w spec.Workload, steps int) *spec.Test {
		return &spec.Test{Target: spec.Target{BaseURL: "http://127.0.0.1:1"}, Scenarios: []spec.Scenario{{Name: "s", Workload: w, Steps: make([]spec.Step, steps)}}}
	}
	bad := []*spec.Test{
		mk(spec.Workload{Model: "closed", VUs: 11, Duration: spec.Duration(time.Second)}, 1),
		mk(spec.Workload{Model: "open", Rate: 101, VUPool: 5, Duration: spec.Duration(time.Second)}, 1),
		mk(spec.Workload{Model: "open", Rate: 90, VUPool: 5, Duration: spec.Duration(time.Second)}, 3), // 270 rps
		mk(spec.Workload{Model: "closed", VUs: 1, Duration: spec.Duration(2 * time.Minute)}, 1),
	}
	for i, b := range bad {
		if safety.Check(b, safety.Options{Caps: c}).Err() == nil {
			t.Errorf("case %d accepted", i)
		}
	}
	if err := safety.Check(mk(spec.Workload{Model: "closed", VUs: 10, Duration: spec.Duration(time.Minute)}, 1), safety.Options{Caps: c}).Err(); err != nil {
		t.Error(err)
	}
}

// ---- real processes ----

func TestThreeProcessesMergeExactly(t *testing.T) {
	srv, hits := target(t)
	ws := []*proc{startWorker(t, "CL_ID=w1"), startWorker(t, "CL_ID=w2"), startWorker(t, "CL_ID=w3")}
	var ticks []engine.Tick
	det, err := cluster(t, nil).RunDetailed(context.Background(), testPlan(srv.URL, 9, 4*time.Second), urls(ws...), func(tk engine.Tick) { ticks = append(ticks, tk) })
	if err != nil {
		t.Fatal(err)
	}
	res := det.Result
	if res.State != engine.StateDone || det.Degraded {
		t.Fatalf("state=%s degraded=%v %+v", res.State, det.Degraded, det.Workers)
	}
	s := res.Snapshot
	if d := hits.Load() - s.Total.Count; d < 0 || d > 9 {
		t.Fatalf("target saw %d requests, merged count %d", hits.Load(), s.Total.Count)
	}
	var sum int64
	ids := map[string]bool{}
	for _, w := range det.Workers {
		if w.State != StateDone || w.Requests == 0 || w.Skew < 0.6 || w.Skew > 1.4 {
			t.Fatalf("worker %+v", w)
		}
		sum += w.Requests
		ids[w.ID] = true
	}
	if sum != s.Total.Count || len(ids) != 3 {
		t.Fatalf("worker totals %d vs merged %d, ids %v", sum, s.Total.Count, ids)
	}
	if s.Total.Response.P50 < int64(5*time.Millisecond) || s.Total.Response.P99 < s.Total.Response.P50 || s.Total.Service.P50 == 0 {
		t.Fatalf("implausible latency %+v", s.Total.Response)
	}
	if st, ok := s.ByStep[metrics.Series{Scenario: "browse", Step: "home"}]; !ok || st.Count != s.Total.Count {
		t.Fatal("per-step stats missing")
	}
	if s.Iterations < 100 || len(s.Points) < 3 {
		t.Fatalf("iterations=%d points=%d", s.Iterations, len(s.Points))
	}
	var peak int
	for _, tk := range ticks {
		if tk.VUs > peak {
			peak = tk.VUs
		}
	}
	if peak != 9 {
		t.Fatalf("merged VUs %d, want 9", peak)
	}
	if len(ticks) < 3 {
		t.Fatalf("%d ticks", len(ticks))
	}
	var live bool
	for _, tk := range ticks {
		if tk.RPS > 100 && tk.P50 > 0 && tk.VUs == 9 {
			live = true
		}
	}
	if !live {
		t.Fatalf("no live tick with rps/latency/vus: %+v", ticks)
	}
	t.Logf("3 processes: %d requests, %d rps avg, response p50=%v p95=%v p99=%v, skews %.2f/%.2f/%.2f, clock offsets %.2f/%.2f/%.2f ms",
		s.Total.Count, int(s.Total.Count)/len(s.Points), time.Duration(s.Total.Response.P50), time.Duration(s.Total.Response.P95), time.Duration(s.Total.Response.P99),
		det.Workers[0].Skew, det.Workers[1].Skew, det.Workers[2].Skew, det.Workers[0].OffsetMs, det.Workers[1].OffsetMs, det.Workers[2].OffsetMs)
}

func TestLostWorkerDegradesButRunContinues(t *testing.T) {
	srv, _ := target(t)
	ws := []*proc{startWorker(t), startWorker(t), startWorker(t)}
	go func() { time.Sleep(3 * time.Second); ws[1].cmd.Process.Kill() }()
	det, err := cluster(t, nil).RunDetailed(context.Background(), testPlan(srv.URL, 6, 7*time.Second), urls(ws...), nil)
	if err != nil {
		t.Fatal(err)
	}
	w := det.Workers
	if !det.Degraded || w[1].State != StateLost || w[0].State != StateDone || w[2].State != StateDone {
		t.Fatalf("%+v", w)
	}
	if w[1].Requests == 0 || w[0].Requests <= w[1].Requests {
		t.Fatalf("the lost worker should have counted fewer requests: %+v", w)
	}
	if det.Result.Snapshot.Total.Count != w[0].Requests+w[1].Requests+w[2].Requests {
		t.Fatal("what the lost worker reported before dying must stay in the totals")
	}
}

func TestCancelStopsEveryWorker(t *testing.T) {
	srv, hits := target(t)
	ws := []*proc{startWorker(t), startWorker(t)}
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(3 * time.Second); cancel() }()
	det, err := cluster(t, nil).RunDetailed(ctx, testPlan(srv.URL, 4, time.Minute), urls(ws...), nil)
	if err == nil || det == nil || det.Result.State != engine.StateAborted {
		t.Fatalf("err=%v det=%+v", err, det)
	}
	before := hits.Load()
	time.Sleep(800 * time.Millisecond)
	if hits.Load()-before > 2 {
		t.Fatalf("workers kept sending after cancel: %d more", hits.Load()-before)
	}
	for _, w := range det.Workers {
		if w.State != StateStopped {
			t.Fatalf("%+v", w)
		}
	}
	if det.Result.Snapshot.Total.Count == 0 {
		t.Fatal("partial result is empty")
	}
}

func TestAbortOnFailThresholdStopsTheCluster(t *testing.T) {
	srv, hits := target(t)
	ws := []*proc{startWorker(t), startWorker(t)}
	plan := testPlan(srv.URL, 4, time.Minute)
	plan.Thresholds = []spec.Threshold{{Metric: "http_req_duration", Agg: "p50", Op: "<", Value: 1, AbortOn: true}} // 1 ms: impossible (target sleeps 5 ms)
	start := time.Now()
	det, err := cluster(t, nil).RunDetailed(context.Background(), plan, urls(ws...), nil)
	if err != nil {
		t.Fatal(err)
	}
	if det.Result.State != engine.StateAborted || !strings.Contains(det.Result.AbortedBy, "http_req_duration") || det.Result.Passed() {
		t.Fatalf("%+v", det.Result)
	}
	if time.Since(start) > 20*time.Second {
		t.Fatal("abort took too long")
	}
	before := hits.Load()
	time.Sleep(600 * time.Millisecond)
	if hits.Load()-before > 2 {
		t.Fatal("load continued after the abort")
	}
}

func TestWorkerStopsItselfWhenCoordinatorVanishes(t *testing.T) {
	srv, hits := target(t)
	w := startWorker(t)
	c := cluster(t, nil)
	p := &peer{url: w.url}
	if err := c.measure(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	req := RunRequest{RunID: "orphan", Test: *testPlan(srv.URL, 2, time.Minute), Count: 1, StartAt: time.Now().Add(100 * time.Millisecond).Add(p.offset).UnixNano()}
	if err := c.call(context.Background(), "POST", w.url+"/v1/run", req, nil); err != nil {
		t.Fatal(err)
	}
	time.Sleep(1500 * time.Millisecond)
	if hits.Load() == 0 {
		t.Fatal("load never started")
	}
	time.Sleep(5 * time.Second) // the helper's idle stop is 3 s
	before := hits.Load()
	time.Sleep(700 * time.Millisecond)
	if hits.Load() != before {
		t.Fatal("orphaned worker kept sending load")
	}
	var st Status
	if err := c.call(context.Background(), "GET", w.url+"/v1/run/orphan", nil, &st); err != nil || st.State != StateStopped || !strings.Contains(st.Error, "coordinator") {
		t.Fatalf("%+v %v", st, err)
	}
	if st.Export.Total.Count == 0 {
		t.Fatal("stopped worker lost its numbers")
	}
}

func TestSafetyHoldsAtCoordinatorAndAtEveryWorker(t *testing.T) {
	srv, hits := target(t)
	w1, w2 := startWorker(t), startWorker(t, "CL_MAXVUS=2")
	c := cluster(t, nil)
	run := func(p *spec.Test, c *Cluster) error {
		_, err := c.RunDetailed(context.Background(), p, urls(w1, w2), nil)
		return err
	}
	// blocked host: refused before any worker is contacted, even fully "confirmed"
	bad := testPlan("https://duoforge.online", 4, time.Second)
	bad.Safety = spec.Safety{IOwnThis: true, Host: "duoforge.online", Allowlist: []string{"duoforge.online"}}
	cy := cluster(t, func(o *Options) { o.YesHost = "duoforge.online"; o.Allow = []string{"duoforge.online"} })
	if err := run(bad, cy); err == nil || !strings.Contains(err.Error(), "blocklist") {
		t.Fatalf("%v", err)
	}
	// non-local without confirmation
	if err := run(testPlan("https://example.com", 4, time.Second), c); err == nil || !strings.Contains(err.Error(), "refused") {
		t.Fatalf("%v", err)
	}
	// a worker's own cap refuses its share: nothing may start anywhere
	err := run(testPlan(srv.URL, 20, 3*time.Second), c)
	if err == nil || !strings.Contains(err.Error(), "safety rules") {
		t.Fatalf("%v", err)
	}
	time.Sleep(1500 * time.Millisecond)
	if hits.Load() != 0 {
		t.Fatalf("load was sent (%d) although a worker refused", hits.Load())
	}
	// the worker refuses a non-local host even if a rogue coordinator confirms it
	req := RunRequest{RunID: "rogue", Test: *bad, YesHost: "duoforge.online", Count: 1, StartAt: time.Now().Add(time.Second).UnixNano()}
	if err := c.call(context.Background(), "POST", w1.url+"/v1/run", req, nil); err == nil || !strings.Contains(err.Error(), "blocklist") {
		t.Fatalf("worker accepted a blocked host: %v", err)
	}
	other := testPlan("https://example.org", 1, time.Second)
	other.Safety = spec.Safety{IOwnThis: true, Host: "example.org", Allowlist: []string{"example.org"}}
	req = RunRequest{RunID: "rogue2", Test: *other, YesHost: "example.org", Count: 1, StartAt: time.Now().Add(time.Second).UnixNano()}
	if err := c.call(context.Background(), "POST", w1.url+"/v1/run", req, nil); err == nil || !strings.Contains(err.Error(), "allowlist") {
		t.Fatalf("a worker with no allowlist of its own accepted a remote host named by the coordinator's test: %v", err)
	}
}

func TestTLSWithPinnedCertificate(t *testing.T) {
	srv, _ := target(t)
	cert, key, err := GenerateCert(t.TempDir(), []string{"127.0.0.1", "localhost"})
	if err != nil {
		t.Fatal(err)
	}
	w := startWorker(t, "CL_CERT="+cert, "CL_KEY="+key)
	c := cluster(t, func(o *Options) { o.CAFile = cert })
	det, err := c.RunDetailed(context.Background(), testPlan(srv.URL, 2, 2*time.Second), []string{w.url}, nil)
	if err != nil || det.Result.Snapshot.Total.Count == 0 {
		t.Fatalf("%v %+v", err, det)
	}
	other, _, _ := GenerateCert(t.TempDir(), []string{"127.0.0.1"})
	c2 := cluster(t, func(o *Options) { o.CAFile = other })
	if _, err := c2.RunDetailed(context.Background(), testPlan(srv.URL, 2, time.Second), []string{w.url}, nil); err == nil {
		t.Fatal("untrusted certificate accepted")
	}
	c3 := cluster(t, nil) // system roots: self-signed must fail
	if _, err := c3.RunDetailed(context.Background(), testPlan(srv.URL, 2, time.Second), []string{w.url}, nil); err == nil {
		t.Fatal("self-signed certificate accepted without pinning")
	}
}
