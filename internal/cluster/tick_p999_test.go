package cluster

import (
	"context"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/lumiocraft/classload/internal/engine"
	"github.com/lumiocraft/classload/internal/mock"
	"github.com/lumiocraft/classload/internal/scenario"
)

// The merged cluster tick carries p99.9 and the service p95, so the cluster
// dashboard can draw the same lines as a single run.
func TestMergedTickHasP999AndServiceP95(t *testing.T) {
	srv := httptest.NewServer(mock.Handler0(mock.Options{}))
	defer srv.Close()
	yml := `
name: tick
target: {base_url: ` + srv.URL + `}
scenarios:
  - name: s
    workload: {model: open, rate: 100, duration: 4s, prealloc_vus: 8, vu_pool: 20}
    steps:
      - {name: home, http: {path: /}}
`
	test, err := scenario.Load("tick.yaml", strings.NewReader(yml))
	if err != nil {
		t.Fatal(err)
	}
	ws := []*proc{startWorker(t), startWorker(t)}
	var mu sync.Mutex
	var p999, svc int
	_, err = cluster(t, nil).RunDetailed(context.Background(), test, urls(ws...), func(tk engine.Tick) {
		mu.Lock()
		defer mu.Unlock()
		if tk.P999 > 0 {
			p999++
		}
		if tk.P95Service > 0 {
			svc++
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if p999 == 0 || svc == 0 {
		t.Fatalf("ticks with p99.9=%d, service p95=%d; want both > 0", p999, svc)
	}
}
