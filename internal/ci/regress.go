package ci

import (
	"fmt"
	"strconv"
	"strings"
)

// Finding compares one statistic of one metric against a baseline run.
type Finding struct {
	Metric    string  `json:"metric"`
	Stat      string  `json:"stat"`
	Base      float64 `json:"baseline"`
	Now       float64 `json:"current"`
	ChangePct float64 `json:"change_pct"`
	LimitPct  float64 `json:"limit_pct"`
	Regressed bool    `json:"regressed"`
	// Missing names the run that lacks the metric ("baseline", "current" or
	// "baseline and current"). A rule on a metric nobody has fails closed.
	Missing string `json:"missing,omitempty"`
}

func (f Finding) String() string {
	if f.Missing != "" {
		return fmt.Sprintf("%s %s: the metric is not in the %s summary, so it cannot be compared", f.Metric, f.Stat, f.Missing)
	}
	return fmt.Sprintf("%s %s: %s -> %s (%+.1f%%, limit %+.0f%%)", f.Metric, f.Stat, trim(f.Base), trim(f.Now), f.ChangePct, f.LimitPct)
}

func trim(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }

// Rule says how much a statistic may get worse. For latency/error stats a
// rise is worse; for throughput stats (HigherIsBetter) a drop is worse.
type Rule struct {
	Metric         string
	Stat           string
	MaxPct         float64
	HigherIsBetter bool
}

// ParseRules parses "metric:stat:+10%" (latency may rise 10%) and
// "metric:stat:-10%" with a leading "-" meaning higher is better (may drop 10%).
// Example: http_req_duration:p(95):+10%  iterations:rate:-5%
func ParseRules(specs []string) ([]Rule, error) {
	var out []Rule
	for _, s := range specs {
		p := strings.Split(s, ":")
		if len(p) != 3 {
			return nil, fmt.Errorf("regression rule %q: want metric:stat:+10%% or metric:stat:-10%%", s)
		}
		if _, ok := (Metric{}).stat(p[1]); !ok {
			return nil, fmt.Errorf("regression rule %q: unknown statistic %q", s, p[1])
		}
		v := strings.TrimSuffix(strings.TrimSpace(p[2]), "%")
		hib := strings.HasPrefix(v, "-")
		n, err := strconv.ParseFloat(strings.TrimLeft(v, "+-"), 64)
		if err != nil || n < 0 {
			return nil, fmt.Errorf("regression rule %q: bad percentage %q", s, p[2])
		}
		out = append(out, Rule{Metric: p[0], Stat: p[1], MaxPct: n, HigherIsBetter: hib})
	}
	return out, nil
}

// Compare checks the current run against a baseline. A metric missing in
// either run counts as a regression (the test changed shape).
func Compare(base, cur *Summary, rules []Rule) (out []Finding, ok bool) {
	ok = true
	for _, r := range rules {
		f := Finding{Metric: r.Metric, Stat: r.Stat, LimitPct: r.MaxPct}
		if r.HigherIsBetter {
			f.LimitPct = -r.MaxPct
		}
		bm, b1 := base.Metrics[r.Metric]
		cm, c1 := cur.Metrics[r.Metric]
		if !b1 || !c1 {
			f.Regressed = true
			switch {
			case !b1 && !c1:
				f.Missing = "baseline and current"
			case !b1:
				f.Missing = "baseline"
			default:
				f.Missing = "current"
			}
		} else {
			f.Base, _ = bm.stat(r.Stat)
			f.Now, _ = cm.stat(r.Stat)
			switch {
			case f.Base == 0 && f.Now == 0:
			case f.Base == 0:
				f.ChangePct = 100
				f.Regressed = !r.HigherIsBetter
			default:
				f.ChangePct = (f.Now - f.Base) / f.Base * 100
				if r.HigherIsBetter {
					f.Regressed = f.ChangePct < -r.MaxPct
				} else {
					f.Regressed = f.ChangePct > r.MaxPct
				}
			}
		}
		if f.Regressed {
			ok = false
		}
		out = append(out, f)
	}
	return
}
