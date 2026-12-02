package metrics

// Live export to Prometheus remote-write and OpenTelemetry (OTLP/HTTP JSON)
// receivers. Stdlib only: the remote-write protobuf wire format and the snappy
// block format are hand-rolled (literal-only snappy blocks are valid; we just
// never compress). A push failure never disturbs the run; after five
// consecutive failures the endpoint is muted and LastErr reports why.

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"strings"
	"sync"
	"time"
)

// TelemetryPoint is one interval of run data for export. Counters are
// cumulative since the run started; the rest are interval gauges.
type TelemetryPoint struct {
	T             time.Time
	Requests      int64              // cumulative, including failures
	Dropped       int64              // cumulative, generator could not schedule
	Failures      map[string]int64   // cumulative by ErrKind string
	LatencyMS     map[string]float64 // corrected response ms by quantile: "0.5" "0.95" "0.99" "0.999"
	SvcP95MS      float64            // uncorrected service p95, ms
	VUs           int
	GenCPU        float64 // percent of all cores; negative when unknown
	GenRSSMB      float64
	GenFDs        int
	GenGoroutines int
	Saturated     bool
}

// Telemetry pushes points to the configured receivers. The zero value is
// inert. Create with NewTelemetry.
type Telemetry struct {
	run     string
	promURL string
	otelURL string
	client  *http.Client

	mu       sync.Mutex
	promErr  error
	promFail int
	otelErr  error
	otelFail int
}

const telemetryMaxFails = 5

// NewTelemetry configures export for one run. promURL is a Prometheus
// remote-write endpoint (POSTed a snappy WriteRequest per interval); otelURL
// is an OTLP/HTTP receiver base (POSTed JSON to /v1/metrics per interval).
// Empty strings disable the respective receiver.
func NewTelemetry(run, promURL, otelURL string) *Telemetry {
	return &Telemetry{
		run:     run,
		promURL: strings.TrimRight(promURL, "/"),
		otelURL: strings.TrimRight(otelURL, "/"),
		client: &http.Client{Timeout: 5 * time.Second,
			// never follow a redirect: the endpoint the user named is the only place
			// run metrics go, and a redirect could send them (or credentials) elsewhere
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
	}
}

// Active reports whether any receiver is configured and not muted.
func (t *Telemetry) Active() bool {
	if t == nil {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return (t.promURL != "" && t.promFail < telemetryMaxFails) ||
		(t.otelURL != "" && t.otelFail < telemetryMaxFails)
}

// LastErr reports the most recent push error, if any.
func (t *Telemetry) LastErr() error {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.promErr != nil {
		return fmt.Errorf("prometheus remote-write: %w", t.promErr)
	}
	return t.otelErr
}

// Push exports one interval. It never blocks the run: failures are counted
// and the receiver is muted after telemetryMaxFails consecutive errors.
func (t *Telemetry) Push(p TelemetryPoint) {
	if t == nil {
		return
	}
	t.mu.Lock()
	promURL, otelURL := t.promURL, t.otelURL
	promOn := promURL != "" && t.promFail < telemetryMaxFails
	otelOn := otelURL != "" && t.otelFail < telemetryMaxFails
	t.mu.Unlock()

	if promOn {
		body := snappyLiteral(encodeWriteRequest(t.series(p), p.T.UnixMilli()))
		err := t.post(promURL, body, map[string]string{
			"Content-Type":                      "application/x-protobuf",
			"Content-Encoding":                  "snappy",
			"X-Prometheus-Remote-Write-Version": "0.1.0",
		})
		t.mu.Lock()
		if err != nil {
			t.promErr = err
			t.promFail++
		} else {
			t.promErr, t.promFail = nil, 0
		}
		t.mu.Unlock()
	}
	if otelOn {
		body, err := json.Marshal(t.otlp(p))
		if err == nil {
			err = t.post(otelURL+"/v1/metrics", body, map[string]string{"Content-Type": "application/json"})
		}
		t.mu.Lock()
		if err != nil {
			t.otelErr = err
			t.otelFail++
		} else {
			t.otelErr, t.otelFail = nil, 0
		}
		t.mu.Unlock()
	}
}

func (t *Telemetry) post(url string, body []byte, hdr map[string]string) error {
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := t.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("%s: HTTP %d", url, resp.StatusCode)
	}
	return nil
}

// promSeries is one (name, labels, value) row shared by both encoders.
type promSeries struct {
	name   string
	labels [][2]string
	value  float64
}

func (t *Telemetry) series(p TelemetryPoint) []promSeries {
	out := []promSeries{
		{name: "classload_requests_total", value: float64(p.Requests)},
		{name: "classload_dropped_total", value: float64(p.Dropped)},
	}
	kinds := []string{"timeout", "dial", "reset", "fd", "network", "status", "check"}
	for _, k := range kinds {
		out = append(out, promSeries{name: "classload_failures_total",
			labels: [][2]string{{"kind", k}}, value: float64(p.Failures[k])})
	}
	for _, q := range []string{"0.5", "0.95", "0.99", "0.999"} {
		out = append(out, promSeries{name: "classload_latency_ms",
			labels: [][2]string{{"quantile", q}}, value: p.LatencyMS[q]})
	}
	sat := 0.0
	if p.Saturated {
		sat = 1
	}
	out = append(out,
		promSeries{name: "classload_latency_service_ms", labels: [][2]string{{"quantile", "0.95"}}, value: p.SvcP95MS},
		promSeries{name: "classload_vus", value: float64(p.VUs)},
		promSeries{name: "classload_gen_cpu_percent", value: p.GenCPU},
		promSeries{name: "classload_gen_rss_mb", value: p.GenRSSMB},
		promSeries{name: "classload_gen_fds", value: float64(p.GenFDs)},
		promSeries{name: "classload_gen_goroutines", value: float64(p.GenGoroutines)},
		promSeries{name: "classload_saturated", value: sat},
	)
	if t.run != "" {
		for i := range out {
			out[i].labels = append(out[i].labels, [2]string{"run", t.run})
		}
	}
	return out
}

// --- snappy block format, literal-only -------------------------------------

// snappyLiteral encodes b as a valid snappy block using only literal runs.
// A decompressor gets back exactly b; we simply never emit copies.
func snappyLiteral(b []byte) []byte {
	out := appendUvarint(nil, uint64(len(b)))
	for len(b) > 0 {
		n := len(b)
		if n > 65536 {
			n = 65536
		}
		chunk, rest := b[:n], b[n:]
		switch l := n - 1; {
		case l < 60:
			out = append(out, byte(l<<2))
		case l < 256:
			out = append(out, 60<<2, byte(l))
		default:
			out = append(out, 61<<2, byte(l), byte(l>>8))
		}
		out = append(out, chunk...)
		b = rest
	}
	return out
}

// --- prometheus prompb wire format ------------------------------------------

func appendUvarint(b []byte, v uint64) []byte {
	var tmp [binary.MaxVarintLen64]byte
	n := binary.PutUvarint(tmp[:], v)
	return append(b, tmp[:n]...)
}

func appendTag(b []byte, field, wire int) []byte {
	return appendUvarint(b, uint64(field<<3|wire))
}

func appendLen(b []byte, payload []byte) []byte {
	b = appendUvarint(b, uint64(len(payload)))
	return append(b, payload...)
}

func pbString(field int, s string) []byte {
	return appendLen(appendTag(nil, field, 2), []byte(s))
}

func pbLabel(name, value string) []byte {
	return append(pbString(1, name), pbString(2, value)...)
}

func pbSample(value float64, tsMs int64) []byte {
	var f [8]byte
	binary.LittleEndian.PutUint64(f[:], math.Float64bits(value))
	b := append(appendTag(nil, 1, 1), f[:]...) // field 1: fixed64 value
	b = appendTag(b, 2, 0)                     // field 2: varint timestamp
	return appendUvarint(b, uint64(tsMs))
}

func pbTimeSeries(name string, labels [][2]string, value float64, tsMs int64) []byte {
	b := appendLen(appendTag(nil, 1, 2), pbLabel("__name__", name))
	for _, l := range labels {
		b = appendLen(appendTag(b, 1, 2), pbLabel(l[0], l[1]))
	}
	return appendLen(appendTag(b, 2, 2), pbSample(value, tsMs))
}

func encodeWriteRequest(ss []promSeries, tsMs int64) []byte {
	var b []byte
	for _, s := range ss {
		b = appendLen(appendTag(b, 1, 2), pbTimeSeries(s.name, s.labels, s.value, tsMs))
	}
	return b
}

// --- OTLP/HTTP JSON ----------------------------------------------------------

func otlpAttr(key, val string) map[string]any {
	return map[string]any{"key": key, "value": map[string]any{"stringValue": val}}
}

func (t *Telemetry) otlp(p TelemetryPoint) map[string]any {
	ts := fmt.Sprintf("%d", p.T.UnixNano())
	attrs := []any{}
	if t.run != "" {
		attrs = append(attrs, otlpAttr("run", t.run))
	}
	sumDP := func(v int64, extra ...any) map[string]any {
		return map[string]any{"asInt": fmt.Sprintf("%d", v), "timeUnixNano": ts, "attributes": extra}
	}
	gaugeDP := func(v float64, extra ...any) map[string]any {
		return map[string]any{"asDouble": v, "timeUnixNano": ts, "attributes": extra}
	}
	sum := func(name, desc string, dps ...any) map[string]any {
		return map[string]any{"name": name, "description": desc, "unit": "1",
			"sum": map[string]any{"dataPoints": dps, "aggregationTemporality": 2, "isMonotonic": true}}
	}
	gauge := func(name, unit string, dps ...any) map[string]any {
		return map[string]any{"name": name, "unit": unit, "gauge": map[string]any{"dataPoints": dps}}
	}

	failDPs := []any{}
	for _, k := range []string{"timeout", "dial", "reset", "fd", "network", "status", "check"} {
		failDPs = append(failDPs, sumDP(p.Failures[k], append(attrs, otlpAttr("kind", k))...))
	}
	latDPs := []any{}
	for _, q := range []string{"0.5", "0.95", "0.99", "0.999"} {
		latDPs = append(latDPs, gaugeDP(p.LatencyMS[q], append(attrs, otlpAttr("quantile", q))...))
	}
	sat := 0.0
	if p.Saturated {
		sat = 1
	}
	ms := []any{
		sum("classload.requests", "requests sent, including failures", sumDP(p.Requests, attrs...)),
		sum("classload.dropped", "iterations the generator could not schedule", sumDP(p.Dropped, attrs...)),
		sum("classload.failures", "failures by kind", failDPs...),
		gauge("classload.latency_ms", "ms", latDPs...),
		gauge("classload.latency_service_ms", "ms",
			gaugeDP(p.SvcP95MS, append(attrs, otlpAttr("quantile", "0.95"))...)),
		gauge("classload.vus", "1", gaugeDP(float64(p.VUs), attrs...)),
		gauge("classload.gen.cpu_percent", "1", gaugeDP(p.GenCPU, attrs...)),
		gauge("classload.gen.rss_mb", "By", gaugeDP(p.GenRSSMB, attrs...)),
		gauge("classload.gen.fds", "1", gaugeDP(float64(p.GenFDs), attrs...)),
		gauge("classload.gen.goroutines", "1", gaugeDP(float64(p.GenGoroutines), attrs...)),
		gauge("classload.saturated", "1", gaugeDP(sat, attrs...)),
	}
	return map[string]any{"resourceMetrics": []any{map[string]any{
		"resource": map[string]any{"attributes": []any{
			otlpAttr("service.name", "classload"),
			otlpAttr("service.instance.id", t.run),
		}},
		"scopeMetrics": []any{map[string]any{
			"scope":   map[string]any{"name": "classload"},
			"metrics": ms,
		}},
	}}}
}
