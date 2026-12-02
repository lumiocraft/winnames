package ci

import (
	"strings"
	"testing"
)

func TestCompareNamesAMissingMetric(t *testing.T) {
	has := &Summary{Metrics: map[string]Metric{"m": {Count: 1, P95: 5}}}
	none := &Summary{Metrics: map[string]Metric{"other": {Count: 1}}}
	rules := []Rule{{Metric: "m", Stat: "p95", MaxPct: 10}}
	cases := []struct {
		base, cur *Summary
		want      string
	}{
		{none, has, "not in the baseline summary"},
		{has, none, "not in the current summary"},
		{none, none, "not in the baseline and current summary"},
	}
	for _, c := range cases {
		f, ok := Compare(c.base, c.cur, rules)
		if ok || len(f) != 1 || !f[0].Regressed {
			t.Fatalf("a missing metric must fail closed: %+v ok=%v", f, ok)
		}
		if !strings.Contains(f[0].String(), c.want) {
			t.Errorf("%q does not say %q", f[0].String(), c.want)
		}
	}
}
