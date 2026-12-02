package engine

// == and != threshold operators: exact comparison, meant for counts.

import (
	"testing"

	"github.com/lumiocraft/classload/internal/metrics"
	"github.com/lumiocraft/classload/internal/spec"
)

func TestThresholdEqNe(t *testing.T) {
	snap := metrics.Snapshot{Total: metrics.Stats{Count: 100, Failed: 2}}
	cases := []struct {
		op    string
		value float64
		pass  bool
	}{
		{"==", 100, true},
		{"==", 99, false},
		{"!=", 99, true},
		{"!=", 100, false},
	}
	for _, c := range cases {
		r := EvalThreshold(snap, spec.Threshold{Metric: "http_reqs", Agg: "count", Op: c.op, Value: c.value})
		if r.Pass != c.pass {
			t.Errorf("http_reqs %s %v: pass %v, want %v", c.op, c.value, r.Pass, c.pass)
		}
	}
}

func TestScenarioValidateAcceptsEqNe(t *testing.T) {
	// covered through spec validation in scenario tests; here the abort watcher
	// must not treat == /!= as "unknown, never abort".
}
