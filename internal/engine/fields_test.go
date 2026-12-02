package engine_test

// Tests for the step and test fields: form / multipart / body_file bodies,
// extract default and required, group transactions, custom metrics with
// record, setup and teardown, scenario weight, env, pacing, graceful_stop,
// warmup, and file path safety. They all run against the mock or a small
// httptest server.

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lumiocraft/classload/internal/engine"
	"github.com/lumiocraft/classload/internal/httpx"
	"github.com/lumiocraft/classload/internal/mock"
	"github.com/lumiocraft/classload/internal/proto"
	"github.com/lumiocraft/classload/internal/spec"
)

// run1 runs the test against srv and fails on a Run error.
func run1(t *testing.T, srv *httptest.Server, test *spec.Test) *engine.Result {
	t.Helper()
	test.Target = spec.Target{BaseURL: srv.URL}
	hx := httpx.New(httpx.Options{KeepAlive: true})
	res, err := engine.Run(context.Background(), engine.Config{Test: test,
		Transports: map[string]proto.Transport{"http": hx}})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func oneScenario(steps ...spec.Step) spec.Scenario {
	return spec.Scenario{Name: "s",
		Workload: spec.Workload{Model: "closed", VUs: 1, Iterations: 1},
		Steps:    steps}
}

func TestFormBody(t *testing.T) {
	srv := httptest.NewServer(mock.Handler0(mock.Options{}))
	defer srv.Close()
	res := run1(t, srv, &spec.Test{Name: "t", Scenarios: []spec.Scenario{oneScenario(
		spec.Step{Name: "a", HTTP: &spec.HTTPStep{Method: "POST", Path: "/echo",
			Form: map[string]string{"user": "ada", "note": "hi there"}},
			Checks: []spec.Check{
				{Kind: "body_contains", Value: "user=ada"},
				{Kind: "body_contains", Value: "note=hi+there"},
				{Kind: "body_contains", Value: `"content-type":"application/x-www-form-urlencoded"`},
			}})}})
	if f := res.Snapshot.Total.Failed; f != 0 {
		t.Fatalf("%d failed: the form body did not arrive as expected", f)
	}
}

func TestMultipartBody(t *testing.T) {
	srv := httptest.NewServer(mock.Handler0(mock.Options{}))
	defer srv.Close()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "up.txt"), []byte("FILEDATA-123"), 0o644); err != nil {
		t.Fatal(err)
	}
	test := &spec.Test{Name: "t", BaseDir: dir, Scenarios: []spec.Scenario{oneScenario(
		spec.Step{Name: "a", HTTP: &spec.HTTPStep{Method: "POST", Path: "/echo",
			Multipart: []spec.Part{
				{Name: "field", Value: "v1"},
				{Name: "upload", File: "up.txt"},
			}},
			Checks: []spec.Check{
				{Kind: "body_contains", Value: "multipart/form-data"},
				{Kind: "body_contains", Value: `name=\"field\"`}, // the echo body is JSON, so quotes arrive escaped
				{Kind: "body_contains", Value: "v1"},
				{Kind: "body_contains", Value: `name=\"upload\"; filename=\"up.txt\"`},
				{Kind: "body_contains", Value: "FILEDATA-123"},
			}})}}
	res := run1(t, srv, test)
	if f := res.Snapshot.Total.Failed; f != 0 {
		t.Fatalf("%d failed: the multipart body did not arrive as expected", f)
	}
}

func TestBodyFile(t *testing.T) {
	srv := httptest.NewServer(mock.Handler0(mock.Options{}))
	defer srv.Close()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "payload.json"), []byte(`{"hello":"world {{who}}","n":5}`), 0o644); err != nil {
		t.Fatal(err)
	}
	test := &spec.Test{Name: "t", BaseDir: dir, Vars: map[string]string{"who": "ada"},
		Scenarios: []spec.Scenario{oneScenario(
			spec.Step{Name: "a", HTTP: &spec.HTTPStep{Method: "POST", Path: "/echo", BodyFile: "payload.json"},
				Checks: []spec.Check{
					{Kind: "json_eq", Expr: "json.hello", Value: "world ada"}, // a text file is interpolated
					{Kind: "json_eq", Expr: "json.n", Value: "5"},
					{Kind: "body_contains", Value: `"content-type":"application/json"`},
				}})}}
	res := run1(t, srv, test)
	if f := res.Snapshot.Total.Failed; f != 0 {
		t.Fatalf("%d failed: the body_file did not arrive as expected", f)
	}
}

func TestBodyFileEscapeRefused(t *testing.T) {
	srv := httptest.NewServer(mock.Handler0(mock.Options{}))
	defer srv.Close()
	dir := t.TempDir()
	for _, p := range []string{"../secret.txt", "/etc/hostname"} {
		test := &spec.Test{Name: "t", BaseDir: dir, Scenarios: []spec.Scenario{oneScenario(
			spec.Step{Name: "a", HTTP: &spec.HTTPStep{Method: "POST", Path: "/echo", BodyFile: p}})}}
		test.Target = spec.Target{BaseURL: srv.URL}
		hx := httpx.New(httpx.Options{KeepAlive: true})
		_, err := engine.Run(context.Background(), engine.Config{Test: test,
			Transports: map[string]proto.Transport{"http": hx}})
		if err == nil {
			t.Fatalf("body_file %q must be refused before any traffic", p)
		}
	}
}

func TestExtractDefaultUsed(t *testing.T) {
	srv := httptest.NewServer(mock.Handler0(mock.Options{}))
	defer srv.Close()
	res := run1(t, srv, &spec.Test{Name: "t", Scenarios: []spec.Scenario{oneScenario(
		spec.Step{Name: "a", HTTP: &spec.HTTPStep{Method: "GET", Path: "/echo"},
			Extract: []spec.Extract{{Var: "v", From: "body_json", Expr: "not.there", Default: "dflt"}}},
		spec.Step{Name: "b", HTTP: &spec.HTTPStep{Method: "GET", Path: "/echo?x={{v}}"},
			Checks: []spec.Check{{Kind: "body_contains", Value: `"x":["dflt"]`}}},
	)}})
	if f := res.Snapshot.Total.Failed; f != 0 {
		t.Fatalf("%d failed: the extract default was not used", f)
	}
}

func TestExtractRequiredMissFails(t *testing.T) {
	srv := httptest.NewServer(mock.Handler0(mock.Options{}))
	defer srv.Close()
	res := run1(t, srv, &spec.Test{Name: "t", Scenarios: []spec.Scenario{oneScenario(
		spec.Step{Name: "a", HTTP: &spec.HTTPStep{Method: "GET", Path: "/echo"},
			Extract: []spec.Extract{{Var: "v", From: "body_json", Expr: "not.there", Required: true}}},
	)}})
	if res.Snapshot.Total.Failed != 1 {
		t.Fatalf("a required extract that misses must fail the step: %+v", res.Snapshot.Total)
	}
	if res.Snapshot.ChecksFailed == 0 {
		t.Fatal("a required extract miss must count as a failed check")
	}
}

// An optional extract that misses no longer fails the step; the variable is
// simply left unset.
func TestExtractOptionalMissPasses(t *testing.T) {
	srv := httptest.NewServer(mock.Handler0(mock.Options{}))
	defer srv.Close()
	res := run1(t, srv, &spec.Test{Name: "t", Scenarios: []spec.Scenario{oneScenario(
		spec.Step{Name: "a", HTTP: &spec.HTTPStep{Method: "GET", Path: "/echo"},
			Extract: []spec.Extract{{Var: "v", From: "body_json", Expr: "not.there"}}},
	)}})
	if f := res.Snapshot.Total.Failed; f != 0 {
		t.Fatalf("%d failed: an optional extract miss must not fail the step", f)
	}
}

func TestGroupTransactions(t *testing.T) {
	srv := httptest.NewServer(mock.Handler0(mock.Options{}))
	defer srv.Close()
	sc := oneScenario(
		spec.Step{Name: "a", Group: "g", HTTP: &spec.HTTPStep{Method: "GET", Path: "/status/200"}},
		spec.Step{Name: "b", Group: "g", HTTP: &spec.HTTPStep{Method: "GET", Path: "/status/200"}},
		spec.Step{Name: "c", HTTP: &spec.HTTPStep{Method: "GET", Path: "/status/200"}},
	)
	sc.Workload.Iterations = 3
	test := &spec.Test{Name: "t", Scenarios: []spec.Scenario{sc},
		Thresholds: []spec.Threshold{
			{Metric: "group_duration", Agg: "p95", Op: "<", Value: 5000},
			{Metric: "group_failed", Agg: "rate", Op: "<", Value: 0.01},
		}}
	res := run1(t, srv, test)
	if len(res.Groups) != 1 {
		t.Fatalf("want 1 group, got %+v", res.Groups)
	}
	g := res.Groups[0]
	if g.Scenario != "s" || g.Group != "g" || g.Count != 3 || g.Failed != 0 {
		t.Fatalf("bad group stats: %+v", g)
	}
	if g.Duration.P50 <= 0 {
		t.Fatalf("group duration not recorded: %+v", g.Duration)
	}
	for _, th := range res.Thresholds {
		if !th.Pass {
			t.Fatalf("threshold %s must pass: %+v", th.Threshold.Metric, th)
		}
	}
}

func TestCustomMetrics(t *testing.T) {
	srv := httptest.NewServer(mock.Handler0(mock.Options{}))
	defer srv.Close()
	step := spec.Step{Name: "a", HTTP: &spec.HTTPStep{Method: "GET", Path: "/echo"},
		Record: []spec.Record{
			{Metric: "hits", From: "count"},
			{Metric: "sz", From: "size"},
			{Metric: "ok_rate", From: "status"},
			{Metric: "lat", From: "duration"},
		}}
	sc := oneScenario(step)
	sc.Workload.Iterations = 3
	test := &spec.Test{Name: "t",
		Metrics: []spec.MetricDef{
			{Name: "hits", Kind: "counter"},
			{Name: "sz", Kind: "gauge"},
			{Name: "ok_rate", Kind: "rate"},
			{Name: "lat", Kind: "trend"},
		},
		Scenarios: []spec.Scenario{sc},
		Thresholds: []spec.Threshold{
			{Metric: "hits", Agg: "count", Op: ">=", Value: 3},
			{Metric: "ok_rate", Agg: "rate", Op: ">=", Value: 0.99},
			{Metric: "lat", Agg: "max", Op: "<", Value: 5000},
		}}
	res := run1(t, srv, test)
	if len(res.Custom) != 4 {
		t.Fatalf("want 4 custom metrics, got %+v", res.Custom)
	}
	byName := map[string]engine.CustomStats{}
	for _, c := range res.Custom {
		byName[c.Name] = c
		if c.Count != 3 {
			t.Fatalf("metric %s counted %d, want 3", c.Name, c.Count)
		}
	}
	if byName["hits"].Sum != 3 {
		t.Fatalf("counter sum %v, want 3", byName["hits"].Sum)
	}
	if byName["sz"].Max <= 0 || byName["sz"].Last <= 0 {
		t.Fatalf("gauge not filled: %+v", byName["sz"])
	}
	if byName["ok_rate"].Rate != 1 {
		t.Fatalf("rate %v, want 1", byName["ok_rate"].Rate)
	}
	if byName["lat"].P95 <= 0 {
		t.Fatalf("trend percentiles not filled: %+v", byName["lat"])
	}
	for _, th := range res.Thresholds {
		if !th.Pass {
			t.Fatalf("threshold on %s must pass: %+v", th.Threshold.Metric, th)
		}
	}
}

// A record that finds no value is a note, not a failure.
func TestRecordMissIsANote(t *testing.T) {
	srv := httptest.NewServer(mock.Handler0(mock.Options{}))
	defer srv.Close()
	step := spec.Step{Name: "a", HTTP: &spec.HTTPStep{Method: "GET", Path: "/echo"},
		Record: []spec.Record{{Metric: "lat", From: "body_json", Expr: "not.there"}}}
	test := &spec.Test{Name: "t", Metrics: []spec.MetricDef{{Name: "lat", Kind: "trend"}},
		Scenarios: []spec.Scenario{oneScenario(step)}}
	res := run1(t, srv, test)
	if res.Snapshot.Total.Failed != 0 {
		t.Fatal("a record miss must not fail the request")
	}
	if len(res.Notes) == 0 {
		t.Fatal("a record miss must be reported in Notes")
	}
}

func TestSetupAndTeardown(t *testing.T) {
	var setupN, workN, teardownN atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/setup":
			setupN.Add(1)
			fmt.Fprint(w, `{"token":"tok123"}`)
		case "/work":
			workN.Add(1)
			if r.URL.Query().Get("t") != "tok123" {
				w.WriteHeader(400)
				return
			}
			fmt.Fprint(w, "ok")
		case "/teardown":
			teardownN.Add(1)
			fmt.Fprint(w, "ok")
		}
	}))
	defer srv.Close()
	sc := oneScenario(spec.Step{Name: "w", HTTP: &spec.HTTPStep{Method: "GET", Path: "/work?t={{token}}"}})
	sc.Workload.Iterations = 2
	test := &spec.Test{Name: "t",
		Setup:     []spec.Step{{Name: "su", HTTP: &spec.HTTPStep{Method: "GET", Path: "/setup"}, Extract: []spec.Extract{{Var: "token", From: "body_json", Expr: "token", Required: true}}}},
		Teardown:  []spec.Step{{Name: "td", HTTP: &spec.HTTPStep{Method: "GET", Path: "/teardown"}}},
		Scenarios: []spec.Scenario{sc}}
	res := run1(t, srv, test)
	if setupN.Load() != 1 || teardownN.Load() != 1 {
		t.Fatalf("setup ran %d times, teardown %d, want 1 each", setupN.Load(), teardownN.Load())
	}
	if workN.Load() != 2 {
		t.Fatalf("work ran %d times, want 2", workN.Load())
	}
	if res.Snapshot.Total.Failed != 0 {
		t.Fatal("the workload did not see the setup variable")
	}
	if res.Snapshot.Total.Count != 2 {
		t.Fatalf("setup/teardown requests must not be counted: %d requests, want 2", res.Snapshot.Total.Count)
	}
}

func TestSetupFailureAbortsBeforeTraffic(t *testing.T) {
	var workN atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/work" {
			workN.Add(1)
		}
		w.WriteHeader(500)
	}))
	defer srv.Close()
	test := &spec.Test{Name: "t",
		Setup:     []spec.Step{{Name: "su", HTTP: &spec.HTTPStep{Method: "GET", Path: "/setup"}}},
		Scenarios: []spec.Scenario{oneScenario(spec.Step{Name: "w", HTTP: &spec.HTTPStep{Method: "GET", Path: "/work"}})}}
	res := run1(t, srv, test)
	if res.State != engine.StateAborted {
		t.Fatalf("state %s, want aborted", res.State)
	}
	if workN.Load() != 0 {
		t.Fatalf("the workload started after a failed setup: %d requests", workN.Load())
	}
}

func TestWeightedScenariosShareOneWorkload(t *testing.T) {
	srv := httptest.NewServer(mock.Handler0(mock.Options{}))
	defer srv.Close()
	leader := spec.Scenario{Name: "a", Weight: 3,
		Workload: spec.Workload{Model: "closed", VUs: 1, Iterations: 40},
		Steps:    []spec.Step{{Name: "sa", HTTP: &spec.HTTPStep{Method: "GET", Path: "/status/200"}}}}
	follower := spec.Scenario{Name: "b", Weight: 1,
		Steps: []spec.Step{{Name: "sb", HTTP: &spec.HTTPStep{Method: "GET", Path: "/status/200"}}}}
	res := run1(t, srv, &spec.Test{Name: "t", Scenarios: []spec.Scenario{leader, follower}})
	na := res.Snapshot.ByScenario["a"].Count
	nb := res.Snapshot.ByScenario["b"].Count
	if na+nb != 40 {
		t.Fatalf("a=%d b=%d, want 40 requests together", na, nb)
	}
	if na == 0 || nb == 0 {
		t.Fatalf("both scenarios must run: a=%d b=%d", na, nb)
	}
	if float64(na) < float64(nb) {
		t.Fatalf("the heavier scenario should run more: a=%d b=%d", na, nb)
	}
}

func TestScenarioEnv(t *testing.T) {
	srv := httptest.NewServer(mock.Handler0(mock.Options{}))
	defer srv.Close()
	sc := oneScenario(spec.Step{Name: "a", HTTP: &spec.HTTPStep{Method: "GET", Path: "/echo",
		Headers: map[string]string{"X-Who": "{{who}}"}},
		Checks: []spec.Check{{Kind: "body_contains", Value: `"x-who":"scenA"`}}})
	sc.Env = map[string]string{"who": "scenA"}
	res := run1(t, srv, &spec.Test{Name: "t", Scenarios: []spec.Scenario{sc}})
	if f := res.Snapshot.Total.Failed; f != 0 {
		t.Fatalf("%d failed: the scenario env did not reach the step", f)
	}
}

func TestPacingStretchesIterations(t *testing.T) {
	srv := httptest.NewServer(mock.Handler0(mock.Options{}))
	defer srv.Close()
	sc := oneScenario(spec.Step{Name: "a", HTTP: &spec.HTTPStep{Method: "GET", Path: "/status/200"}})
	sc.Workload.Iterations = 3
	sc.Workload.PerVU = true
	sc.Pacing = spec.Duration(150 * time.Millisecond)
	res := run1(t, srv, &spec.Test{Name: "t", Scenarios: []spec.Scenario{sc}})
	if d := res.Ended.Sub(res.Started); d < 400*time.Millisecond {
		t.Fatalf("3 paced iterations took %v, want at least about 450ms", d)
	}
	if res.Snapshot.Total.Count != 3 {
		t.Fatalf("%d requests, want 3", res.Snapshot.Total.Count)
	}
}

func TestGracefulStopCutsInflight(t *testing.T) {
	srv := httptest.NewServer(mock.Handler0(mock.Options{SlowBodyChunk: 100 * time.Millisecond}))
	defer srv.Close()
	sc := spec.Scenario{Name: "s",
		Workload:     spec.Workload{Model: "closed", VUs: 1, Duration: spec.Duration(300 * time.Millisecond)},
		GracefulStop: spec.Duration(100 * time.Millisecond),
		Steps:        []spec.Step{{Name: "a", HTTP: &spec.HTTPStep{Method: "GET", Path: "/slow?chunks=20"}}}}
	res := run1(t, srv, &spec.Test{Name: "t", Scenarios: []spec.Scenario{sc}})
	// one iteration needs 2s on the mock; graceful_stop must cut it near 400ms
	if d := res.Ended.Sub(res.Started); d > 1500*time.Millisecond {
		t.Fatalf("run took %v: graceful_stop did not cut the in-flight iteration", d)
	}
}

func TestWarmupDiscardsSamples(t *testing.T) {
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
	}))
	defer srv.Close()
	test := &spec.Test{Name: "t", Warmup: spec.Duration(500 * time.Millisecond),
		Scenarios: []spec.Scenario{{Name: "s",
			Workload: spec.Workload{Model: "closed", VUs: 2, Duration: spec.Duration(1500 * time.Millisecond)},
			Steps:    []spec.Step{{Name: "a", HTTP: &spec.HTTPStep{Method: "GET", Path: "/"}}}}}}
	res := run1(t, srv, test)
	all := hits.Load()
	counted := res.Snapshot.Total.Count
	if counted == 0 || counted >= all {
		t.Fatalf("warmup did not discard: %d of %d requests counted", counted, all)
	}
}

func TestWeightedPacingComesFromLeader(t *testing.T) {
	srv := httptest.NewServer(mock.Handler0(mock.Options{}))
	defer srv.Close()
	leader := oneScenario(spec.Step{Name: "a", HTTP: &spec.HTTPStep{Method: "GET", Path: "/status/200"}})
	leader.Name = "lead"
	leader.Weight = 0.0001 // almost every iteration picks the follower
	leader.Workload.Iterations = 3
	leader.Pacing = spec.Duration(150 * time.Millisecond)
	follower := oneScenario(spec.Step{Name: "b", HTTP: &spec.HTTPStep{Method: "GET", Path: "/status/200"}})
	follower.Name = "follow"
	follower.Weight = 1
	res := run1(t, srv, &spec.Test{Name: "t", Scenarios: []spec.Scenario{leader, follower}})
	if d := res.Ended.Sub(res.Started); d < 400*time.Millisecond {
		t.Fatalf("3 iterations in a weighted mix took %v: the leader's pacing was not applied to followers", d)
	}
	if res.Snapshot.Total.Count != 3 {
		t.Fatalf("%d requests, want 3", res.Snapshot.Total.Count)
	}
}
