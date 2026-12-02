package report

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"strings"
	"testing"
	"time"

	"github.com/lumiocraft/classload/internal/engine"
	"github.com/lumiocraft/classload/internal/metrics"
	"github.com/lumiocraft/classload/internal/spec"
)

func ms(ns float64) int64 { return int64(ns * 1e6) }

func fixture() (*spec.Test, *engine.Result) {
	started := time.Date(2026, 12, 2, 15, 0, 0, 0, time.UTC)
	ended := started.Add(3 * time.Minute)
	t0 := &spec.Test{
		Name:   "checkout-spike",
		Target: spec.Target{BaseURL: "http://localhost:8811"},
	}
	snap := metrics.Snapshot{
		Started: started,
		Taken:   ended,
		Total: metrics.Stats{
			Count:    12000,
			Failed:   36,
			Dropped:  0,
			BytesIn:  24 * 1024 * 1024,
			BytesOut: 3 * 1024 * 1024,
			Response: metrics.Dist{Min: ms(4), Max: ms(900), Mean: ms(80), P50: ms(60), P90: ms(150), P95: ms(210), P99: ms(480), P999: ms(700)},
			Service:  metrics.Dist{Min: ms(4), Max: ms(850), Mean: ms(78), P50: ms(59), P90: ms(145), P95: ms(200), P99: ms(460), P999: ms(680)},
		},
		ByStep: map[metrics.Series]metrics.Stats{
			{Scenario: "checkout", Step: "list"}: {
				Count:    8000,
				Failed:   12,
				Response: metrics.Dist{Min: ms(4), Max: ms(600), Mean: ms(60), P50: ms(45), P90: ms(110), P95: ms(160), P99: ms(320), P999: ms(500)},
				Service:  metrics.Dist{Min: ms(4), Max: ms(590), Mean: ms(59), P50: ms(44), P90: ms(108), P95: ms(155), P99: ms(310), P999: ms(490)},
			},
			{Scenario: "checkout", Step: "pay"}: {
				Count:    4000,
				Failed:   24,
				Response: metrics.Dist{Min: ms(8), Max: ms(900), Mean: ms(120), P50: ms(95), P90: ms(230), P95: ms(300), P99: ms(480), P999: ms(700)},
				Service:  metrics.Dist{Min: ms(8), Max: ms(850), Mean: ms(118), P50: ms(93), P90: ms(225), P95: ms(290), P99: ms(460), P999: ms(680)},
			},
		},
		Points: []metrics.Point{
			{T: started.Add(0 * time.Second), Count: 55, VUs: 10, BytesIn: 1000},
			{T: started.Add(1 * time.Second), Count: 62, VUs: 20, BytesIn: 1100},
			{T: started.Add(2 * time.Second), Count: 70, VUs: 30, BytesIn: 1200},
		},
	}
	res := &engine.Result{
		State:    engine.StateDone,
		Started:  started,
		Ended:    ended,
		Snapshot: snap,
		Thresholds: []engine.ThresholdResult{
			{Threshold: spec.Threshold{Metric: "http_req_duration", Agg: "p95", Op: "<", Value: 250}, Actual: 210, Unit: "ms", Pass: true},
			{Threshold: spec.Threshold{Metric: "http_req_failed", Agg: "rate", Op: "<", Value: 0.001}, Actual: 0.003, Unit: "", Pass: false},
		},
	}
	return t0, res
}

func TestBuildGateContract(t *testing.T) {
	t0, res := fixture()
	doc, err := Build(t0, res)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if doc.Name != "checkout-spike" {
		t.Errorf("Name = %q", doc.Name)
	}
	if doc.DurationS != 180 {
		t.Errorf("DurationS = %v, want 180", doc.DurationS)
	}
	// Gate summary keys must be present with the exact names.
	for _, key := range []string{"count", "rate", "min", "max", "avg", "med", "p90", "p95", "p99", "p99_9"} {
		raw, err := json.Marshal(doc.Metrics[MetricLatency])
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatal(err)
		}
		if _, ok := m[key]; !ok {
			t.Errorf("metric %q missing gate key %q", MetricLatency, key)
		}
	}
	if got := doc.Metrics[MetricRequests].Count; got != 12000 {
		t.Errorf("requests count = %v, want 12000", got)
	}
	if got := doc.Metrics[MetricRequests].Rate; got != 12000.0/180.0 {
		t.Errorf("requests rate = %v", got)
	}
	if got := doc.Metrics[MetricFailures].Rate; got != 36.0/12000.0 {
		t.Errorf("failures rate = %v", got)
	}
	if got := doc.Metrics[MetricLatency].P95; got != 210 {
		t.Errorf("latency p95 = %v ms, want 210", got)
	}
	tagged, ok := doc.Metrics["latency_ms{step:checkout/pay}"]
	if !ok {
		t.Fatalf("missing tagged step metric; keys: %v", SortedKeys(doc.Metrics))
	}
	if tagged.P95 != 300 {
		t.Errorf("tagged step p95 = %v, want 300", tagged.P95)
	}
	if doc.Meta.Passed {
		t.Error("Meta.Passed = true, want false (one threshold fails)")
	}
	if len(doc.Thresholds) != 2 || !doc.Thresholds[0].Pass || doc.Thresholds[1].Pass {
		t.Errorf("threshold rows wrong: %+v", doc.Thresholds)
	}
	if len(doc.Steps) != 2 {
		t.Errorf("steps = %d, want 2", len(doc.Steps))
	}
	if len(doc.RPS) != 3 || doc.RPS[2] != 70 {
		t.Errorf("rps series = %v", doc.RPS)
	}
	if len(doc.KPIs) == 0 {
		t.Error("no KPIs")
	}
}

func TestBuildWarnings(t *testing.T) {
	t0, res := fixture()
	res.Snapshot.Total.Dropped = 500
	res.AbortedBy = "p99 > 500ms"
	doc, err := Build(t0, res)
	if err != nil {
		t.Fatal(err)
	}
	if len(doc.Meta.Warnings) != 2 {
		t.Fatalf("warnings = %v", doc.Meta.Warnings)
	}
}

func TestJSONWriter(t *testing.T) {
	t0, res := fixture()
	doc, _ := Build(t0, res)
	var buf bytes.Buffer
	if err := (JSONWriter{}).Write(&buf, doc); err != nil {
		t.Fatal(err)
	}
	var top map[string]any
	if err := json.Unmarshal(buf.Bytes(), &top); err != nil {
		t.Fatalf("writer output not JSON: %v", err)
	}
	for _, key := range []string{"name", "duration_s", "metrics"} {
		if _, ok := top[key]; !ok {
			t.Errorf("top-level gate key %q missing", key)
		}
	}
}

func TestHTMLWriter(t *testing.T) {
	t0, res := fixture()
	doc, _ := Build(t0, res)
	var buf bytes.Buffer
	if err := (HTMLWriter{}).Write(&buf, doc); err != nil {
		t.Fatal(err)
	}
	page := buf.String()
	if strings.Contains(page, dataPlaceholder) {
		t.Error("data placeholder not replaced")
	}
	if !strings.Contains(page, `"name":"checkout-spike"`) {
		t.Error("run data JSON missing from page")
	}
	if !strings.Contains(page, "</html>") {
		t.Error("page truncated")
	}
	// A hostile name must never break out of the script block.
	doc.Meta.Name = `evil</script><script>alert(1)</script>`
	buf.Reset()
	if err := (HTMLWriter{}).Write(&buf, doc); err != nil {
		t.Fatal(err)
	}
	if strings.Count(buf.String(), "</script>") != 2 {
		t.Errorf("script breakout: found %d closing script tags", strings.Count(buf.String(), "</script>"))
	}
}

func TestJUnitWriter(t *testing.T) {
	t0, res := fixture()
	doc, _ := Build(t0, res)
	var buf bytes.Buffer
	if err := (JUnitWriter{}).Write(&buf, doc); err != nil {
		t.Fatal(err)
	}
	var suites junitSuites
	if err := xml.Unmarshal(buf.Bytes(), &suites); err != nil {
		t.Fatalf("not XML: %v", err)
	}
	if suites.Tests != 2 || suites.Failures != 1 {
		t.Errorf("tests=%d failures=%d, want 2/1", suites.Tests, suites.Failures)
	}
}

func TestCSVWriter(t *testing.T) {
	t0, res := fixture()
	doc, _ := Build(t0, res)
	var buf bytes.Buffer
	if err := (CSVWriter{}).Write(&buf, doc); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	for _, want := range []string{"metric,value", "latency_ms.p95,210", "latency_ms{step:checkout/list}.p95,160"} {
		if !strings.Contains(out, want) {
			t.Errorf("csv missing %q\n%s", want, out)
		}
	}
}

func TestOpenMetricsWriter(t *testing.T) {
	t0, res := fixture()
	doc, _ := Build(t0, res)
	var buf bytes.Buffer
	if err := (OpenMetricsWriter{}).Write(&buf, doc); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	for _, want := range []string{"classload_latency_ms{stat=\"p95\"", "classload_requests{stat=\"count\"", "# EOF\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("openmetrics missing %q", want)
		}
	}
	if !strings.HasSuffix(out, "# EOF\n") {
		t.Error("openmetrics must end with # EOF")
	}
}

func TestDiff(t *testing.T) {
	t0, res := fixture()
	now, _ := Build(t0, res)

	base := *now
	base.Metrics = map[string]Metric{}
	for k, v := range now.Metrics {
		base.Metrics[k] = v
	}
	// Baseline: faster latency, lower error rate, fewer requests.
	lat := base.Metrics[MetricLatency]
	lat.Med, lat.P95, lat.P99 = 50, 180, 400
	base.Metrics[MetricLatency] = lat
	fail := base.Metrics[MetricFailures]
	fail.Rate = 0.001
	base.Metrics[MetricFailures] = fail
	req := base.Metrics[MetricRequests]
	req.Count, req.Rate = 11000, 11000.0/180.0
	base.Metrics[MetricRequests] = req

	rows := Diff(&base, now)
	byLabel := map[string]CompareRow{}
	for _, r := range rows {
		byLabel[r.Label] = r
	}
	if r := byLabel["p95"]; r.Cls != "up-bad" {
		t.Errorf("p95 cls = %q, want up-bad (%+v)", r.Cls, r)
	}
	if r := byLabel["Error rate"]; r.Cls != "up-bad" {
		t.Errorf("error rate cls = %q, want up-bad (%+v)", r.Cls, r)
	}
	if r := byLabel["Requests"]; r.Cls != "neutral" {
		t.Errorf("requests cls = %q, want neutral", r.Cls)
	}
	if r := byLabel["Avg RPS"]; r.Cls != "down-good" {
		t.Errorf("avg rps cls = %q, want down-good", r.Cls)
	}

	// Equal runs are all neutral.
	for _, r := range Diff(now, now) {
		if r.Cls != "neutral" {
			t.Errorf("self-diff %q cls = %q, want neutral", r.Label, r.Cls)
		}
	}

	// WithCompare attaches deltas to matching KPI cards.
	withCmp := WithCompare(now, &base)
	found := false
	for _, k := range withCmp.KPIs {
		if k.Label == "p95 latency" {
			found = true
			if k.Delta == nil || k.Delta.Cls != "up-bad" {
				t.Errorf("p95 KPI delta = %+v", k.Delta)
			}
		}
	}
	if !found {
		t.Error("p95 latency KPI missing")
	}
	if len(withCmp.Compare) == 0 {
		t.Error("compare rows missing")
	}
}

func TestWritersRegistry(t *testing.T) {
	names := map[string]bool{}
	for _, w := range Writers() {
		names[w.Name()] = true
		if w.Ext() == "" {
			t.Errorf("writer %s has empty extension", w.Name())
		}
	}
	for _, want := range []string{"html", "json", "csv", "junit", "openmetrics"} {
		if !names[want] {
			t.Errorf("writer %q not registered", want)
		}
	}
	if WriterByName("html") == nil || WriterByName("nope") != nil {
		t.Error("WriterByName lookup wrong")
	}
}

func TestTargetCredentialsAreRedacted(t *testing.T) {
	x, res := fixture()
	x.Target.BaseURL = "https://bob:hunter2@shop.example.org/?api_key=SECRET99&page=1"
	doc, err := Build(x, res)
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, w := range Writers() {
		if err := w.Write(&b, doc); err != nil {
			t.Fatal(err)
		}
	}
	if strings.Contains(b.String(), "hunter2") || strings.Contains(b.String(), "SECRET99") {
		t.Error("credentials from the target URL reached a report")
	}
}

func TestBuildFillsLatencySeriesAndHist(t *testing.T) {
	t0, res := fixture()
	for i := range res.Snapshot.Points {
		res.Snapshot.Points[i].P50Ns = int64(10+i) * 1e6
		res.Snapshot.Points[i].P95Ns = int64(50+i) * 1e6
		res.Snapshot.Points[i].P99Ns = int64(90+i) * 1e6
		res.Snapshot.Points[i].SvcP95Ns = int64(48+i) * 1e6
	}
	res.Snapshot.Hist = []int64{5, 40, 30, 10, 2}
	doc, err := Build(t0, res)
	if err != nil {
		t.Fatal(err)
	}
	if len(doc.Latency.P95) != 3 || doc.Latency.P95[2] != 52 {
		t.Errorf("p95 series = %v", doc.Latency.P95)
	}
	if len(doc.Latency.ServiceP95) != 3 || doc.Latency.ServiceP95[0] != 48 {
		t.Errorf("service p95 series = %v", doc.Latency.ServiceP95)
	}
	if len(doc.Latency.P50) != 3 || len(doc.Latency.P99) != 3 {
		t.Error("p50/p99 series missing")
	}
	if len(doc.Hist) != 5 || doc.Hist[1] != 40 {
		t.Errorf("hist = %v", doc.Hist)
	}
	// HistLabels come from the shared 1ms*1.42^i grid: 1, 1.42, 2.02...
	if len(doc.HistLabels) != 5 || doc.HistLabels[0] != "1" {
		t.Errorf("hist labels = %v", doc.HistLabels)
	}
}

func TestBuildWithoutPercentilesHidesPanels(t *testing.T) {
	t0, res := fixture() // Points carry no percentile fields, no Hist
	doc, err := Build(t0, res)
	if err != nil {
		t.Fatal(err)
	}
	if doc.Latency.P95 != nil || doc.Latency.ServiceP95 != nil {
		t.Error("empty percentile data must leave series nil so the page hides the panel")
	}
	if doc.Hist != nil {
		t.Error("no histogram data must leave Hist nil")
	}
	if len(doc.Latency.Labels) != 3 || len(doc.Latency.VUs) != 3 {
		t.Error("labels and VU series must always be present")
	}
}
