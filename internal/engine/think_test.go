package engine_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/lumiocraft/classload/internal/engine"
	"github.com/lumiocraft/classload/internal/httpx"
	"github.com/lumiocraft/classload/internal/metrics"
	"github.com/lumiocraft/classload/internal/proto"
	"github.com/lumiocraft/classload/internal/safety"
	"github.com/lumiocraft/classload/internal/spec"
)

// Think time applies after every step, including the last one of a
// single-step scenario (k6 sleep semantics).
func TestThinkAppliesToSingleStep(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	defer srv.Close()
	test := &spec.Test{Name: "t", Target: spec.Target{BaseURL: srv.URL},
		Scenarios: []spec.Scenario{{Name: "s",
			Workload: spec.Workload{Model: "closed", VUs: 2, Duration: spec.Duration(2 * time.Second)},
			Think:    spec.Think{Kind: "fixed", Mean: spec.Duration(100 * time.Millisecond)},
			Steps:    []spec.Step{{Name: "a", HTTP: &spec.HTTPStep{Method: "GET", Path: "/"}}}}}}
	hx := httpx.New(httpx.Options{KeepAlive: true})
	res, err := engine.Run(context.Background(), engine.Config{Test: test, Options: safety.Options{},
		Transports: map[string]proto.Transport{"http": hx}})
	if err != nil {
		t.Fatal(err)
	}
	n := res.Snapshot.Total.Count
	// 2 VUs * 2s / 100ms = about 40; without think it would be thousands.
	if n < 20 || n > 50 {
		t.Fatalf("got %d requests, want about 40", n)
	}
	if d := res.Ended.Sub(res.Started); d > 2500*time.Millisecond {
		t.Fatalf("elapsed %v, want about 2s", d)
	}
}

func TestMaxRPSCapEnforcedAtRuntime(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	defer srv.Close()
	test := &spec.Test{Name: "t", Target: spec.Target{BaseURL: srv.URL},
		Scenarios: []spec.Scenario{{Name: "s",
			Workload: spec.Workload{Model: "closed", VUs: 10, Duration: spec.Duration(2 * time.Second)},
			Steps:    []spec.Step{{Name: "a", HTTP: &spec.HTTPStep{Method: "GET", Path: "/"}}}}}}
	var d safety.Decision
	d.Effective.MaxRPS = 100
	hx := httpx.New(httpx.Options{KeepAlive: true})
	res, err := engine.Run(context.Background(), engine.Config{Test: test, Decision: d,
		Transports: map[string]proto.Transport{"http": hx}})
	if err != nil {
		t.Fatal(err)
	}
	if n := res.Snapshot.Total.Count; n > 260 || n < 120 {
		t.Fatalf("got %d requests in 2s with cap 100/s", n)
	}
}

func TestInstantFailuresBackOff(t *testing.T) {
	test := &spec.Test{Name: "t", Target: spec.Target{BaseURL: "http://127.0.0.1:1"},
		Scenarios: []spec.Scenario{{Name: "s",
			Workload: spec.Workload{Model: "closed", VUs: 2, Duration: spec.Duration(2 * time.Second)},
			Steps:    []spec.Step{{Name: "a", HTTP: &spec.HTTPStep{Method: "GET", Path: "/"}}}}}}
	hx := httpx.New(httpx.Options{KeepAlive: true})
	res, err := engine.Run(context.Background(), engine.Config{Test: test,
		Transports: map[string]proto.Transport{"http": hx}})
	if err != nil {
		t.Fatal(err)
	}
	if n := res.Snapshot.Total.Count; n > 2000 {
		t.Fatalf("%d failed requests in 2s: instant failures are not backing off", n)
	}
	if res.Snapshot.Total.Failed == 0 {
		t.Fatal("failures must still be counted")
	}
}

func TestUnknownThresholdFails(t *testing.T) {
	r := engine.EvalThreshold(metricsEmptySnapshot(), spec.Threshold{Metric: "nonsense", Agg: "p95", Op: "<", Value: 1})
	if r.Pass || r.Invalid == "" {
		t.Fatalf("unknown metric must fail: %+v", r)
	}
}

func TestDroppedRateThreshold(t *testing.T) {
	var snap metrics.Snapshot
	snap.Total.Count, snap.Total.Dropped = 100, 25
	r := engine.EvalThreshold(snap, spec.Threshold{Metric: "dropped_rate", Agg: "rate", Op: "<", Value: 0.1})
	if r.Actual != 0.25 || r.Pass {
		t.Fatalf("%+v", r)
	}
}
