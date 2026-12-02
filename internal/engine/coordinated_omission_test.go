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

// Coordinated omission: when the generator cannot send on schedule (here a
// MaxRPS cap below the arrival rate, with a slow server saturating the run),
// the uncorrected service latency stays at the server's ~100ms while the wait
// a real user would have seen keeps growing. The corrected response latency
// (measured from the intended start) must expose that queueing; a tool that
// only reports service latency would call this run fast.
func TestCoordinatedOmissionCorrectedLatency(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(100 * time.Millisecond)
	}))
	defer srv.Close()

	run := func(maxRPS float64) metrics.Stats {
		test := &spec.Test{Name: "t", Target: spec.Target{BaseURL: srv.URL},
			Scenarios: []spec.Scenario{{Name: "s",
				Workload: spec.Workload{Model: "open", Rate: 50, Duration: spec.Duration(3 * time.Second)},
				Steps:    []spec.Step{{Name: "a", HTTP: &spec.HTTPStep{Method: "GET", Path: "/"}}}}}}
		var d safety.Decision
		d.Effective.MaxRPS = maxRPS
		hx := httpx.New(httpx.Options{KeepAlive: true})
		res, err := engine.Run(context.Background(), engine.Config{Test: test, Decision: d,
			Transports: map[string]proto.Transport{"http": hx}})
		if err != nil {
			t.Fatal(err)
		}
		return res.Snapshot.Total
	}

	// Saturated: arrivals at 50/s, cap lets only 25/s through, so the queue
	// grows ~1.25s per second of run and corrected latency must show it.
	sat := run(25)
	if sat.Count < 140 || sat.Count > 150 {
		t.Fatalf("got %d requests, want about 150", sat.Count)
	}
	svc95 := time.Duration(sat.Service.P95)
	resp95 := time.Duration(sat.Response.P95)
	t.Logf("saturated: service p95 %v, corrected p95 %v", svc95, resp95)
	if svc95 > 500*time.Millisecond {
		t.Fatalf("service p95 %v, want near the 100ms server latency", svc95)
	}
	if resp95 < time.Second {
		t.Fatalf("corrected p95 %v hides the queue: want >= 1s with a 25/s cap under 50/s arrivals", resp95)
	}
	if resp95 < 3*svc95 {
		t.Fatalf("corrected p95 %v not clearly above service p95 %v", resp95, svc95)
	}

	// Control: same run without the cap keeps up, corrected ~= service. If
	// this fails the divergence above is not coming from saturation.
	ok := run(0)
	t.Logf("control: service p95 %v, corrected p95 %v", time.Duration(ok.Service.P95), time.Duration(ok.Response.P95))
	if d := time.Duration(ok.Response.P95); d > 500*time.Millisecond {
		t.Fatalf("uncapped corrected p95 %v, want near service latency", d)
	}
}
