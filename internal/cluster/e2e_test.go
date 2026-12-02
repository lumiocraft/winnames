package cluster

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lumiocraft/classload/internal/mock"
	"github.com/lumiocraft/classload/internal/scenario"
)

// Real engine, real mock target, three separate worker processes, a test
// file loaded the way `classload run` loads it (profiles already expanded).
func TestRealEngineOpenAndClosedOnMock(t *testing.T) {
	srv := httptest.NewServer(mock.Handler0(mock.Options{}))
	defer srv.Close()
	yml := `
name: e2e
target: {base_url: ` + srv.URL + `}
scenarios:
  - name: steady
    workload: {model: open, rate: 90, duration: 5s, prealloc_vus: 9, vu_pool: 30}
    steps:
      - {name: home, http: {path: /}}
  - name: users
    workload: {model: closed, profile: spike, vus: 9, duration: 5s}
    think: {kind: fixed, min: 50ms, max: 50ms}
    steps:
      - {name: home, http: {path: /}}
thresholds:
  - {metric: http_req_failed, agg: rate, op: "<", value: 0.01}
  - {metric: http_req_duration, agg: p95, op: "<", value: 1000}
`
	test, err := scenario.Load("e2e.yaml", strings.NewReader(yml))
	if err != nil {
		t.Fatal(err)
	}
	ws := []*proc{startWorker(t), startWorker(t), startWorker(t)}
	det, err := cluster(t, nil).RunDetailed(context.Background(), test, urls(ws...), nil)
	if err != nil {
		t.Fatal(err)
	}
	if det.Degraded || !det.Result.Passed() {
		t.Fatalf("degraded=%v passed=%v %+v", det.Degraded, det.Result.Passed(), det.Result.Thresholds)
	}
	s := det.Result.Snapshot
	steady := s.ByScenario["steady"]
	// 90/s for 5 s over three workers: about 450 arrivals, none dropped.
	if steady.Count < 400 || steady.Count > 470 || steady.Dropped != 0 {
		t.Fatalf("steady count=%d dropped=%d", steady.Count, steady.Dropped)
	}
	if s.ByScenario["users"].Count < 100 {
		t.Fatalf("users count=%d", s.ByScenario["users"].Count)
	}
	var sum int64
	for _, w := range det.Workers {
		sum += w.Requests
		if w.State != StateDone {
			t.Errorf("%s: %s", w.URL, w.State)
		}
	}
	if sum != s.Total.Count {
		t.Fatalf("workers sum %d, merged %d", sum, s.Total.Count)
	}
	t.Logf("steady=%d users=%d total=%d p95=%.1fms", steady.Count, s.ByScenario["users"].Count, s.Total.Count, float64(s.Total.Response.P95)/1e6)
}
