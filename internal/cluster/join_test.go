package cluster

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

func postJoin(h http.Handler, token, body string) int {
	r := httptest.NewRequest("POST", "/v1/join", bytes.NewReader([]byte(body)))
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w.Code
}

func TestRegistryRules(t *testing.T) {
	if _, err := NewRegistry("short", 0); err == nil {
		t.Fatal("short token accepted")
	}
	reg, _ := NewRegistry(tok, time.Second)
	now := time.Now()
	reg.Now = func() time.Time { return now }
	h := reg.Handler()
	if c := postJoin(h, "", `{"url":"http://127.0.0.1:9"}`); c != 401 {
		t.Fatalf("no token: %d", c)
	}
	if c := postJoin(h, "wrong-wrong-wrong-wrong", `{"url":"http://127.0.0.1:9"}`); c != 401 {
		t.Fatalf("wrong token: %d", c)
	}
	for _, bad := range []string{`{"url":"http://10.0.0.5:7070"}`, `{"url":"ftp://x"}`, `{"url":"https://a b"}`, `{"url":"https://user@evil.example"}`, `nonsense`} {
		if c := postJoin(h, tok, bad); c != 400 {
			t.Errorf("%s accepted: %d", bad, c)
		}
	}
	if c := postJoin(h, tok, `{"url":"https://w1.example:7070/","id":"a"}`); c != 200 {
		t.Fatalf("good join: %d", c)
	}
	postJoin(h, tok, `{"url":"http://127.0.0.1:9","id":"b"}`)
	postJoin(h, tok, `{"url":"http://127.0.0.1:10","id":"c","busy":true}`)
	if l := reg.Live(); len(l) != 2 {
		t.Fatalf("live %v (busy workers must not be listed)", l)
	}
	now = now.Add(2 * time.Second)
	if l := reg.Live(); len(l) != 0 {
		t.Fatalf("stale workers kept: %v", l)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if _, err := reg.Wait(ctx, 1); err == nil {
		t.Fatal("Wait returned with nobody joined")
	}
}

func TestAutoJoinAndBreakdown(t *testing.T) {
	srv, hits := target(t)
	reg, _ := NewRegistry(tok, 5*time.Second)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	addrc := make(chan string, 1)
	go reg.Serve(ctx, "127.0.0.1:0", "", "", false, func(a string) { addrc <- a })
	regURL := "http://" + <-addrc
	ws := []*proc{startWorker(t, "CL_JOIN="+regURL), startWorker(t, "CL_JOIN="+regURL), startWorker(t, "CL_JOIN="+regURL)}
	wctx, wcancel := context.WithTimeout(ctx, 10*time.Second)
	defer wcancel()
	live, err := reg.Wait(wctx, 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(live) != 3 {
		t.Fatalf("%v", live)
	}
	for _, p := range ws {
		found := false
		for _, u := range live {
			found = found || u == p.url
		}
		if !found {
			t.Fatalf("%s did not join: %v", p.url, live)
		}
	}
	var mu sync.Mutex
	var seen [][]WorkerResult
	c := cluster(t, func(o *Options) {
		o.OnWorkers = func(w []WorkerResult) { mu.Lock(); seen = append(seen, w); mu.Unlock() }
	})
	det, err := c.RunJoined(ctx, reg, 3, testPlan(srv.URL, 9, 4*time.Second), nil)
	if err != nil {
		t.Fatal(err)
	}
	if det.Degraded || len(det.Workers) != 3 || det.Result.Snapshot.Total.Count < 200 {
		t.Fatalf("%+v", det)
	}
	if got := det.Result.Snapshot.Total.Count; got > hits.Load() || got < hits.Load()-9 {
		t.Fatalf("merged %d, target saw %d", got, hits.Load())
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) < 3 {
		t.Fatalf("OnWorkers called %d times", len(seen))
	}
	var sawVUs bool
	for _, s := range seen {
		if len(s) != 3 {
			t.Fatalf("%d workers in breakdown", len(s))
		}
		for _, w := range s {
			sawVUs = sawVUs || w.VUs == 3
		}
	}
	if !sawVUs {
		t.Fatal("no live per-worker VUs (3 each) seen in the breakdown")
	}
	for _, w := range det.Workers {
		if w.SkewFlag {
			t.Errorf("even split flagged: %+v", w)
		}
	}
}

func TestSkewFlag(t *testing.T) {
	mk := func(n int64) *peer {
		p := &peer{state: StateDone}
		p.export.Total.Count = n
		return p
	}
	ws, _ := buildWorkers([]*peer{mk(1000), mk(1000), mk(100)}, 10)
	if ws[2].SkewFlag != true || ws[0].SkewFlag {
		t.Fatalf("%+v", ws)
	}
	ws, _ = buildWorkers([]*peer{mk(10), mk(1)}, 10)
	if ws[0].SkewFlag || ws[1].SkewFlag {
		t.Fatal("flagged on too little data")
	}
}
