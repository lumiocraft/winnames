package scenario

import (
	"strings"
	"testing"
)

func TestArrivalPhaseAndRateMustBeFinite(t *testing.T) {
	base := `
name: x
target: {base_url: "http://127.0.0.1:1"}
scenarios:
  - name: s
    workload: {model: open, rate: RATE, duration: 2s, prealloc_vus: 1, vu_pool: 2, arrival_phase: PHASE}
    steps: [{name: a, http: {path: /}}]
`
	for _, tc := range []struct {
		rate, phase string
		ok          bool
	}{{"10", "0", true}, {"10", "0.5", true}, {"10", ".nan", false}, {"10", "-0.1", false}, {"10", "1", false}, {"10", ".inf", false}, {".nan", "0", false}, {".inf", "0", false}} {
		y := strings.NewReplacer("RATE", tc.rate, "PHASE", tc.phase).Replace(base)
		_, err := Load("x.yaml", strings.NewReader(y))
		if (err == nil) != tc.ok {
			t.Errorf("rate=%s phase=%s: err=%v, want ok=%v", tc.rate, tc.phase, err, tc.ok)
		}
	}
}
