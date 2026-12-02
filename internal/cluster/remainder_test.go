package cluster

import (
	"context"
	"math"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/lumiocraft/classload/internal/mock"
	"github.com/lumiocraft/classload/internal/scenario"
)

func TestRunWindowUsesPlanLengthOnlyForCleanRuns(t *testing.T) {
	test, err := scenario.Load("w.yaml", strings.NewReader(`
name: w
target: {base_url: "http://127.0.0.1:1"}
scenarios:
  - name: s
    workload: {model: closed, vus: 1, duration: 8s}
    steps: [{name: a, http: {path: /}}]
`))
	if err != nil {
		t.Fatal(err)
	}
	if got := runWindow(test, 10, true); got != 8*time.Second {
		t.Errorf("clean run: %v, want 8s", got)
	}
	if got := runWindow(test, 10, false); got != 10*time.Second {
		t.Errorf("stopped run: %v, want the 10 measured points", got)
	}
	if got := runWindow(test, 7, true); got != 7*time.Second {
		t.Errorf("fewer points than the plan: %v, want 7s", got)
	}
}

// 100 arrivals/s for 5 s over three workers is 500, not 498, and the per-worker
// req/s add up to the merged rate.
func TestOpenRateRemainderAndAvgWindow(t *testing.T) {
	srv := httptest.NewServer(mock.Handler0(mock.Options{}))
	defer srv.Close()
	test, err := scenario.Load("r.yaml", strings.NewReader(`
name: r
target: {base_url: `+srv.URL+`}
scenarios:
  - name: steady
    workload: {model: open, rate: 100, duration: 5s, prealloc_vus: 9, vu_pool: 30}
    steps: [{name: home, http: {path: /}}]
`))
	if err != nil {
		t.Fatal(err)
	}
	ws := []*proc{startWorker(t), startWorker(t), startWorker(t)}
	det, err := cluster(t, nil).RunDetailed(context.Background(), test, urls(ws...), nil)
	if err != nil {
		t.Fatal(err)
	}
	st := det.Result.Snapshot.ByScenario["steady"]
	if st.Count != 500 || st.Dropped != 0 {
		t.Fatalf("arrivals=%d dropped=%d, want 500 and 0", st.Count, st.Dropped)
	}
	var sum float64
	for _, w := range det.Workers {
		sum += w.AvgRPS
	}
	if math.Abs(sum-100) > 5 {
		t.Errorf("per-worker avg req/s add up to %.1f, want about 100", sum)
	}
}
