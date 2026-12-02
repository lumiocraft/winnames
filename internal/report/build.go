package report

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"time"

	"github.com/lumiocraft/classload/internal/engine"
	"github.com/lumiocraft/classload/internal/metrics"
	"github.com/lumiocraft/classload/internal/safety"
	"github.com/lumiocraft/classload/internal/spec"
)

// Build turns a finished run into the document. Percentile time series
// and the latency histogram are filled when the metrics snapshot
// exposes them; the page hides those panels when they are empty.
func Build(t *spec.Test, r *engine.Result) (*RunDoc, error) {
	if r == nil {
		return nil, fmt.Errorf("report: nil engine result")
	}
	snap := r.Snapshot
	tot := snap.Total
	respMs := nsToMSDist(tot.Response)

	doc := &RunDoc{
		Name:      testName(t),
		DurationS: r.Ended.Sub(r.Started).Seconds(),
		Metrics:   gateMetrics(snap),
		Meta: Meta{
			Name:        testName(t),
			Target:      testTarget(t),
			Version:     version,
			Started:     r.Started.Format(time.RFC3339),
			Ended:       r.Ended.Format(time.RFC3339),
			DurationSec: r.Ended.Sub(r.Started).Seconds(),
			Passed:      r.Passed(),
			State:       string(r.State),
		},
		RPS:        rpsSeries(snap),
		Thresholds: thresholdRows(r.Thresholds),
		Steps:      stepRows(snap),
	}
	if r.AbortedBy != "" {
		doc.Meta.Warnings = append(doc.Meta.Warnings, "aborted: "+r.AbortedBy)
	}
	if r.Knee != nil {
		doc.Meta.Warnings = append(doc.Meta.Warnings,
			fmt.Sprintf("knee at %.0f req/s (%d VUs, %.1fs into the run): %s", r.Knee.Rate, r.Knee.VUs, r.Knee.At.Seconds(), r.Knee.Threshold))
	}
	if tot.Dropped > 0 {
		doc.Meta.Warnings = append(doc.Meta.Warnings,
			fmt.Sprintf("generator could not sustain the requested rate: %d iterations dropped - treat latencies as a lower bound", tot.Dropped))
	}

	// Time series: per-second percentiles and the run histogram the
	// metrics store now exports. Seconds without latency samples carry
	// zero values; the page still draws the line through them.
	points := snap.FullPoints() // a trailing partial second would fake a final dip
	n := len(points)
	labels := make([]string, n)
	vus := make([]int, n)
	p50 := make([]float64, n)
	p95 := make([]float64, n)
	p99 := make([]float64, n)
	svc95 := make([]float64, n)
	havePct := false
	for i, p := range points {
		s := int(p.T.Sub(snap.Started).Seconds())
		if s < 0 {
			s = 0
		}
		labels[i] = fmt.Sprintf("%d:%02d", s/60, s%60)
		vus[i] = p.VUs
		p50[i] = nsToMS(p.P50Ns)
		p95[i] = nsToMS(p.P95Ns)
		p99[i] = nsToMS(p.P99Ns)
		svc95[i] = nsToMS(p.SvcP95Ns)
		if p.P95Ns > 0 {
			havePct = true
		}
	}
	doc.Latency = LatencySeries{Labels: labels, VUs: vus}
	if havePct {
		doc.Latency.P50 = p50
		doc.Latency.P95 = p95
		doc.Latency.P99 = p99
		doc.Latency.ServiceP95 = svc95
	}
	if len(snap.Hist) > 0 {
		doc.Hist = snap.Hist
		doc.HistLabels = make([]string, len(snap.Hist))
		for i := range snap.Hist {
			doc.HistLabels[i] = trimNum(metrics.BucketLowerMs(i))
		}
	}

	doc.KPIs = buildKPIs(snap, respMs)
	if r.Knee != nil {
		doc.KPIs = append([]KPI{{Label: "knee", Value: fmt.Sprintf("%.0f", r.Knee.Rate), Unit: "req/s"}}, doc.KPIs...)
	}
	return doc, nil
}

// version is stamped into reports; cmd may override it at link time.
var version = "0.1.0"

// SetVersion lets the CLI stamp the real build version into reports.
func SetVersion(v string) {
	if v != "" {
		version = v
	}
}

func testName(t *spec.Test) string {
	if t == nil || t.Name == "" {
		return "run"
	}
	return t.Name
}

func testTarget(t *spec.Test) string {
	if t == nil {
		return ""
	}
	// Reports are shared files: never carry credentials in the target URL.
	return safety.RedactURL(t.Target.BaseURL)
}

func nsToMS(v int64) float64 { return float64(v) / 1e6 }

type msDist struct{ min, max, mean, p50, p90, p95, p99, p999 float64 }

func nsToMSDist(d metrics.Dist) msDist {
	return msDist{nsToMS(d.Min), nsToMS(d.Max), nsToMS(d.Mean), nsToMS(d.P50),
		nsToMS(d.P90), nsToMS(d.P95), nsToMS(d.P99), nsToMS(d.P999)}
}

// gateMetrics fills the gate-contract metric map: totals plus one entry
// per step, tagged "latency_ms{step:scenario/step}".
func gateMetrics(snap metrics.Snapshot) map[string]Metric {
	out := map[string]Metric{}
	tot := snap.Total
	out[MetricRequests] = Metric{
		Count: float64(tot.Count),
		Rate:  rate(tot.Count, snap),
	}
	failRate := 0.0
	if tot.Count > 0 {
		failRate = float64(tot.Failed) / float64(tot.Count)
	}
	out[MetricFailures] = Metric{Count: float64(tot.Failed), Rate: failRate}
	out[MetricBytesIn] = Metric{Count: float64(tot.BytesIn), Rate: rate(tot.BytesIn, snap)}
	out[MetricLatency] = distToMetric(tot.Response)
	out[MetricLatencySvc] = distToMetric(tot.Service)

	keys := make([]string, 0, len(snap.ByStep))
	for k := range snap.ByStep {
		keys = append(keys, stepTag(k))
	}
	sort.Strings(keys)
	byTag := map[string]metrics.Series{}
	for k := range snap.ByStep {
		byTag[stepTag(k)] = k
	}
	for _, tag := range keys {
		st := snap.ByStep[byTag[tag]]
		out[fmt.Sprintf("latency_ms{step:%s}", tag)] = distToMetric(st.Response)
	}
	return out
}

func stepTag(s metrics.Series) string {
	if s.Step == "" {
		return s.Scenario
	}
	return s.Scenario + "/" + s.Step
}

func rate(count int64, snap metrics.Snapshot) float64 {
	d := snap.Taken.Sub(snap.Started).Seconds()
	if d <= 0 {
		return 0
	}
	return float64(count) / d
}

func distToMetric(d metrics.Dist) Metric {
	return Metric{
		Count: 0, // per-metric count lives on the requests entry
		Min:   nsToMS(d.Min),
		Max:   nsToMS(d.Max),
		Avg:   nsToMS(d.Mean),
		Med:   nsToMS(d.P50),
		P90:   nsToMS(d.P90),
		P95:   nsToMS(d.P95),
		P99:   nsToMS(d.P99),
		P999:  nsToMS(d.P999),
	}
}

func rpsSeries(snap metrics.Snapshot) []float64 {
	points := snap.FullPoints() // drop a trailing partial second (run ended into it)
	out := make([]float64, len(points))
	for i, p := range points {
		out[i] = float64(p.Count) // points are one second wide
	}
	return out
}

func thresholdRows(results []engine.ThresholdResult) []ThresholdRow {
	rows := make([]ThresholdRow, 0, len(results))
	for _, tr := range results {
		th := tr.Threshold
		expr := fmt.Sprintf("%s %s %s%s", th.Agg, th.Op, trimNum(th.Value), unitSuffix(tr.Unit))
		if th.Scenario != "" || th.Step != "" {
			scope := th.Scenario
			if th.Step != "" {
				scope += "/" + th.Step
			}
			expr = fmt.Sprintf("%s{%s} %s", th.Metric, scope, expr)
		} else {
			expr = th.Metric + " " + expr
		}
		rows = append(rows, ThresholdRow{
			Check:  th.Metric + " " + th.Agg,
			Expr:   expr,
			Actual: trimNum(tr.Actual) + unitSuffix(tr.Unit),
			Pass:   tr.Pass,
		})
	}
	return rows
}

func unitSuffix(u string) string {
	if u == "" || u == "%" {
		return u
	}
	return " " + u
}

func stepRows(snap metrics.Snapshot) []StepRow {
	keys := make([]metrics.Series, 0, len(snap.ByStep))
	for k := range snap.ByStep {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].Scenario != keys[j].Scenario {
			return keys[i].Scenario < keys[j].Scenario
		}
		return keys[i].Step < keys[j].Step
	})
	rows := make([]StepRow, 0, len(keys))
	for _, k := range keys {
		st := snap.ByStep[k]
		rows = append(rows, StepRow{
			Scenario: k.Scenario,
			Step:     k.Step,
			Count:    st.Count,
			Failed:   st.Failed,
			P50:      nsToMS(st.Response.P50),
			P95:      nsToMS(st.Response.P95),
			P99:      nsToMS(st.Response.P99),
			Max:      nsToMS(st.Response.Max),
			SvcP95:   nsToMS(st.Service.P95),
		})
	}
	return rows
}

func buildKPIs(snap metrics.Snapshot, resp msDist) []KPI {
	tot := snap.Total
	errPct := 0.0
	if tot.Count > 0 {
		errPct = 100 * float64(tot.Failed) / float64(tot.Count)
	}
	peakRPS := 0.0
	peakVUs := 0
	for _, p := range snap.FullPoints() {
		if float64(p.Count) > peakRPS {
			peakRPS = float64(p.Count)
		}
		if p.VUs > peakVUs {
			peakVUs = p.VUs
		}
	}
	return []KPI{
		{Label: "Requests", Value: comma(tot.Count)},
		{Label: "Errors", Value: fmt.Sprintf("%.2f", errPct), Unit: "%"},
		{Label: "p95 latency", Value: fmt.Sprintf("%.0f", resp.p95), Unit: "ms"},
		{Label: "p99 latency", Value: fmt.Sprintf("%.0f", resp.p99), Unit: "ms"},
		{Label: "Peak RPS", Value: comma(int64(peakRPS))},
		{Label: "Peak VUs", Value: fmt.Sprintf("%d", peakVUs)},
		{Label: "Data received", Value: humanBytes(tot.BytesIn)},
	}
}

func comma(v int64) string {
	s := fmt.Sprintf("%d", v)
	neg := ""
	if len(s) > 0 && s[0] == '-' {
		neg, s = "-", s[1:]
	}
	out := make([]byte, 0, len(s)+len(s)/3)
	for i := 0; i < len(s); i++ {
		if i > 0 && (len(s)-i)%3 == 0 {
			out = append(out, ',')
		}
		out = append(out, s[i])
	}
	return neg + string(out)
}

func humanBytes(n int64) string {
	units := []string{"B", "KB", "MB", "GB", "TB"}
	f := float64(n)
	i := 0
	for f >= 1024 && i < len(units)-1 {
		f /= 1024
		i++
	}
	if i == 0 {
		return fmt.Sprintf("%d B", n)
	}
	return fmt.Sprintf("%.1f %s", f, units[i])
}

// trimNum prints a float without a trailing ".0" (250 not 250.0),
// rounds display noise above 1 to two decimals, and keeps small
// values to four significant digits (0.003 stays 0.003, a fail ratio
// prints as 0.01066, never 0.010663822980538524).
func trimNum(v float64) string {
	if v == float64(int64(v)) {
		return fmt.Sprintf("%d", int64(v))
	}
	if math.Abs(v) >= 1 {
		v = math.Round(v*100) / 100
		return strconv.FormatFloat(v, 'f', -1, 64)
	}
	return strconv.FormatFloat(v, 'g', 4, 64)
}
