package abort

import (
	"testing"
	"time"

	"github.com/lumiocraft/classload/internal/spec"
)

func TestWatcher(t *testing.T) {
	ts := []spec.Threshold{{Metric: "http_req_duration", Agg: "p95", Op: "<", Value: 300, AbortOn: true}, {Metric: "x", Agg: "avg", Op: "<", Value: 1}}
	cur, n := 900.0, 500.0
	val := func(spec.Threshold) (float64, float64, bool) { return cur, n, true }
	w := &Watcher{Grace: 5 * time.Second, MinSamples: 100}
	t0 := time.Unix(1000, 0)
	if w.Check(ts, val, t0) != -1 {
		t.Fatal("grace")
	}
	if w.Check(ts, val, t0.Add(6*time.Second)) != 0 {
		t.Fatal("abort after grace")
	}
	cur = 100
	w.Check(ts, val, t0.Add(7*time.Second))
	cur = 900
	if w.Check(ts, val, t0.Add(8*time.Second)) != -1 {
		t.Fatal("recovery resets")
	}
	n = 5
	w2 := &Watcher{MinSamples: 100}
	if w2.Check(ts, val, t0) != -1 {
		t.Fatal("cold start")
	}
}
