package ci

import (
	"testing"
	"time"

	"github.com/lumiocraft/classload/internal/engine"
	"github.com/lumiocraft/classload/internal/metrics"
	"github.com/lumiocraft/classload/internal/spec"
)

func realResult() *engine.Result {
	st := metrics.NewStore()
	t0 := time.Now()
	for i := 0; i < 100; i++ {
		start := t0.Add(time.Duration(i) * 100 * time.Millisecond) // spread over ~10s: rates divide by the time samples cover
		s := metrics.Sample{Scenario: "login", Step: "submit", Protocol: "http", Intended: start, Start: start, End: start.Add(time.Duration(10+i) * time.Millisecond), Status: 200}
		if i%10 == 0 {
			s.Status, s.Err = 500, metrics.ErrStatus
		}
		st.Record(s)
	}
	st.Iteration("login", true)
	st.Check(true)
	st.Check(false)
	return &engine.Result{State: engine.StateDone, Started: t0, Ended: t0.Add(10 * time.Second), Snapshot: st.Snapshot()}
}

func TestFromResultAndGate(t *testing.T) {
	s := FromResult("t", realResult())
	d := s.Metrics["http_req_duration"]
	if d.Count != 100 || d.P95 < 100 || d.P95 > 115 || d.Min < 9 {
		t.Fatalf("duration %+v", d)
	}
	if f := s.Metrics["http_req_failed"]; f.Rate != 0.1 {
		t.Fatalf("failed %+v", f)
	}
	if h := s.Metrics["http_reqs"]; h.Rate != 10 {
		t.Fatalf("rps %+v", h)
	}
	if c := s.Metrics["checks"]; c.Rate != 0.5 {
		t.Fatalf("checks %+v", c)
	}
	for _, k := range []string{"http_req_duration{scenario:login}", "http_req_duration{scenario:login,step:submit}", "http_req_service_duration"} {
		if _, ok := s.Metrics[k]; !ok {
			t.Fatalf("missing %s in %v", k, s.Keys())
		}
	}
	ts, err := FromSpec([]spec.Threshold{
		{Metric: "http_req_duration", Scenario: "login", Step: "submit", Agg: "p95", Op: "<", Value: 50},
		{Metric: "http_req_failed", Agg: "rate", Op: "<", Value: 0.2},
	})
	if err != nil {
		t.Fatal(err)
	}
	res, ok := Evaluate(s, ts)
	if ok || res[0].Pass || !res[1].Pass {
		t.Fatalf("%+v", res)
	}
	if _, err := FromSpec([]spec.Threshold{{Metric: "m", Agg: "p77", Op: "<"}}); err == nil {
		t.Fatal("bad agg")
	}
}
