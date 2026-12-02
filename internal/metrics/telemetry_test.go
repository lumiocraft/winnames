package metrics

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// snappyDecodeLiteral decodes a snappy block that uses only literal runs,
// which is all snappyLiteral ever emits.
func snappyDecodeLiteral(t *testing.T, b []byte) []byte {
	t.Helper()
	n, off := binary.Uvarint(b)
	if n == 0 && off <= 0 && len(b) > 0 {
		t.Fatalf("bad preamble")
	}
	out := make([]byte, 0, n)
	i := off
	for i < len(b) {
		tag := b[i]
		i++
		if tag&3 != 0 {
			t.Fatalf("non-literal element tag %x", tag)
		}
		l := int(tag >> 2)
		switch {
		case l < 60:
			l++
		case l == 60:
			l = int(b[i]) + 1
			i++
		case l == 61:
			l = int(b[i]) | int(b[i+1])<<8
			l++
			i += 2
		default:
			t.Fatalf("literal len uses %d bytes", l-59)
		}
		out = append(out, b[i:i+l]...)
		i += l
	}
	if uint64(len(out)) != n {
		t.Fatalf("decoded %d bytes, preamble said %d", len(out), n)
	}
	return out
}

func TestSnappyLiteralRoundTrip(t *testing.T) {
	for _, size := range []int{0, 1, 59, 60, 61, 255, 256, 700, 65536, 65537, 150000} {
		in := bytes.Repeat([]byte("classload-metrics-"), size/18+1)[:size]
		got := snappyDecodeLiteral(t, snappyLiteral(in))
		if !bytes.Equal(got, in) {
			t.Fatalf("size %d: round trip mismatch", size)
		}
	}
}

func testPoint() TelemetryPoint {
	return TelemetryPoint{
		T:        time.UnixMilli(1700000000123),
		Requests: 4200, Dropped: 7,
		Failures:  map[string]int64{"timeout": 3, "dial": 2, "status": 5},
		LatencyMS: map[string]float64{"0.5": 12, "0.95": 48, "0.99": 92, "0.999": 130},
		SvcP95MS:  44, VUs: 8,
		GenCPU: 61.5, GenRSSMB: 88.2, GenFDs: 41, GenGoroutines: 120, Saturated: true,
	}
}

func TestPushPrometheusRemoteWrite(t *testing.T) {
	var gotBody []byte
	var gotHdr http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHdr = r.Header
		gotBody, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	tel := NewTelemetry("nightly", srv.URL, "")
	if !tel.Active() {
		t.Fatal("configured telemetry must be active")
	}
	tel.Push(testPoint())
	if err := tel.LastErr(); err != nil {
		t.Fatalf("push: %v", err)
	}
	if gotHdr.Get("Content-Type") != "application/x-protobuf" ||
		gotHdr.Get("Content-Encoding") != "snappy" ||
		gotHdr.Get("X-Prometheus-Remote-Write-Version") != "0.1.0" {
		t.Errorf("remote-write headers: %v", gotHdr)
	}
	raw := snappyDecodeLiteral(t, gotBody)
	// The protobuf payload embeds names and label strings verbatim; check the
	// series contract is on the wire.
	for _, want := range []string{
		"__name__", "classload_requests_total", "classload_dropped_total",
		"classload_failures_total", "kind", "timeout",
		"classload_latency_ms", "quantile", "0.999",
		"classload_latency_service_ms",
		"classload_vus", "classload_gen_cpu_percent", "classload_gen_rss_mb",
		"classload_gen_fds", "classload_gen_goroutines", "classload_saturated",
		"run", "nightly",
	} {
		if !bytes.Contains(raw, []byte(want)) {
			t.Errorf("payload missing %q", want)
		}
	}
	// One varint 1700000000123 (the sample timestamp) must appear.
	var ts [binary.MaxVarintLen64]byte
	tn := binary.PutUvarint(ts[:], 1700000000123)
	if !bytes.Contains(raw, ts[:tn]) {
		t.Error("payload missing the sample timestamp")
	}
}

func TestPushOTLPHttpJSON(t *testing.T) {
	var gotPath string
	var gotBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotBody, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	tel := NewTelemetry("nightly", "", srv.URL)
	tel.Push(testPoint())
	if err := tel.LastErr(); err != nil {
		t.Fatalf("push: %v", err)
	}
	if gotPath != "/v1/metrics" {
		t.Errorf("path %q, want /v1/metrics", gotPath)
	}
	var doc map[string]any
	if err := json.Unmarshal(gotBody, &doc); err != nil {
		t.Fatalf("OTLP body is not JSON: %v", err)
	}
	rm := doc["resourceMetrics"].([]any)[0].(map[string]any)
	sm := rm["scopeMetrics"].([]any)[0].(map[string]any)
	names := map[string]map[string]any{}
	for _, m := range sm["metrics"].([]any) {
		mm := m.(map[string]any)
		names[mm["name"].(string)] = mm
	}
	for _, want := range []string{
		"classload.requests", "classload.dropped", "classload.failures",
		"classload.latency_ms", "classload.latency_service_ms", "classload.vus",
		"classload.gen.cpu_percent", "classload.saturated",
	} {
		if names[want] == nil {
			t.Errorf("OTLP metrics missing %q", want)
		}
	}
	// Requests counter: monotonic sum carrying the cumulative value.
	sum := names["classload.requests"]["sum"].(map[string]any)
	if sum["isMonotonic"] != true || sum["aggregationTemporality"].(float64) != 2 {
		t.Errorf("requests sum shape: %v", sum)
	}
	dp := sum["dataPoints"].([]any)[0].(map[string]any)
	if dp["asInt"] != "4200" {
		t.Errorf("requests asInt %v, want 4200", dp["asInt"])
	}
	// Latency gauge carries one data point per quantile.
	lat := names["classload.latency_ms"]["gauge"].(map[string]any)
	if len(lat["dataPoints"].([]any)) != 4 {
		t.Errorf("latency dataPoints %d, want 4", len(lat["dataPoints"].([]any)))
	}
}

func TestTelemetryMutesAfterFailures(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	tel := NewTelemetry("r", srv.URL, srv.URL)
	for i := 0; i < telemetryMaxFails; i++ {
		tel.Push(testPoint())
	}
	if tel.Active() {
		t.Error("both receivers failing must mute the exporter")
	}
	if tel.LastErr() == nil || !strings.Contains(tel.LastErr().Error(), "HTTP 500") {
		t.Errorf("LastErr %v", tel.LastErr())
	}
}

func TestTelemetryZeroValueInert(t *testing.T) {
	var tel *Telemetry
	tel.Push(testPoint()) // must not panic
	if tel.Active() || tel.LastErr() != nil {
		t.Error("nil telemetry must be inert")
	}
}
