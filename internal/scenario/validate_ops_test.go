package scenario

import (
	"strings"
	"testing"

	"github.com/lumiocraft/classload/internal/spec"
)

func thresholdTest(op string) *spec.Test {
	return &spec.Test{
		Name: "ops",
		Target: spec.Target{
			BaseURL: "http://127.0.0.1",
		},
		Safety: spec.Safety{IOwnThis: true, Host: "127.0.0.1:80"},
		Scenarios: []spec.Scenario{{
			Name:     "s",
			Workload: spec.Workload{Model: "open", Rate: 1, Duration: spec.Duration(1e9)},
			Steps:    []spec.Step{{Name: "home", HTTP: &spec.HTTPStep{Path: "/x"}}},
		}},
		Thresholds: []spec.Threshold{
			{Metric: "http_reqs", Agg: "count", Op: op, Value: 1},
		},
	}
}

func TestValidateThresholdEqNe(t *testing.T) {
	for _, op := range []string{"==", "!=", "<", "<=", ">", ">="} {
		if errs := Validate(thresholdTest(op)); len(errs) != 0 {
			t.Errorf("op %q rejected: %v", op, errs)
		}
	}
	for _, op := range []string{"=", "!", "===", "=<"} {
		errs := Validate(thresholdTest(op))
		found := false
		for _, e := range errs {
			if strings.Contains(e.Error(), "op ") {
				found = true
			}
		}
		if !found {
			t.Errorf("op %q: want an op validation error, got %v", op, errs)
		}
	}
}
