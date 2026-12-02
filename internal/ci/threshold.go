package ci

import (
	"fmt"
	"strconv"
	"strings"
)

// Threshold is one pass/fail rule such as `p(95)<500` on a metric.
type Threshold struct {
	Metric string  `json:"metric"`
	Expr   string  `json:"expr"`
	Stat   string  `json:"stat"`
	Op     string  `json:"op"`
	Value  float64 `json:"value"`
}

// Result is the outcome of one Threshold.
type Result struct {
	Threshold
	Actual float64 `json:"actual"`
	Pass   bool    `json:"pass"`
	Error  string  `json:"error,omitempty"`
}

var ops = []string{"<=", ">=", "==", "!=", "<", ">"}

// ParseThreshold parses `p(95)<500`. Spaces are ignored.
func ParseThreshold(metric, expr string) (Threshold, error) {
	t := Threshold{Metric: metric, Expr: expr}
	e := strings.ReplaceAll(expr, " ", "")
	for _, op := range ops {
		if i := strings.Index(e, op); i > 0 {
			stat, val := e[:i], e[i+len(op):]
			v, err := strconv.ParseFloat(val, 64)
			if err != nil {
				return t, fmt.Errorf("threshold %q on %s: bad number %q", expr, metric, val)
			}
			if _, ok := (Metric{}).stat(stat); !ok {
				return t, fmt.Errorf("threshold %q on %s: unknown statistic %q (use avg, min, max, med, count, rate, p(90), p(95), p(99), p(99.9))", expr, metric, stat)
			}
			t.Stat, t.Op, t.Value = stat, op, v
			return t, nil
		}
	}
	return t, fmt.Errorf("threshold %q on %s: no comparison operator (<, <=, >, >=, ==, !=)", expr, metric)
}

// ParseSet parses "metric: expr" strings, e.g. from repeated --threshold flags.
func ParseSet(specs []string) ([]Threshold, error) {
	var out []Threshold
	for _, s := range specs {
		// tag-scoped metrics carry a colon inside braces: name{tag:value}
		from := 0
		if b := strings.Index(s, "}"); b > 0 && strings.Contains(s[:b], "{") {
			from = b
		}
		i := strings.Index(s[from:], ":")
		if i > 0 {
			i += from
		}
		if i <= 0 {
			return nil, fmt.Errorf("threshold %q: want metric:expr, e.g. http_req_duration:p(95)<500", s)
		}
		expr := s[i+1:]
		t, err := ParseThreshold(strings.TrimSpace(s[:i]), expr)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, nil
}

func compare(a float64, op string, b float64) bool {
	switch op {
	case "<":
		return a < b
	case "<=":
		return a <= b
	case ">":
		return a > b
	case ">=":
		return a >= b
	case "==":
		return a == b
	case "!=":
		return a != b
	}
	return false
}

// Evaluate checks every threshold. A missing metric fails the threshold, so a
// typo cannot make a gate pass silently.
func Evaluate(s *Summary, ts []Threshold) (results []Result, ok bool) {
	ok = true
	for _, t := range ts {
		r := Result{Threshold: t}
		m, found := s.Metrics[t.Metric]
		if !found {
			r.Error = fmt.Sprintf("metric %q not in run (have: %s)", t.Metric, strings.Join(s.names(), ", "))
		} else {
			r.Actual, _ = m.stat(t.Stat)
			r.Pass = compare(r.Actual, t.Op, t.Value)
		}
		if !r.Pass {
			ok = false
		}
		results = append(results, r)
	}
	return
}
