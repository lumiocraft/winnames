package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lumiocraft/classload/internal/dashboard"
	"github.com/lumiocraft/classload/internal/engine"
	"github.com/lumiocraft/classload/internal/metrics"
	"github.com/lumiocraft/classload/internal/mock"
	"github.com/lumiocraft/classload/internal/safety"
	"github.com/lumiocraft/classload/internal/spec"
)

func freeAddr(t *testing.T) string {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().String()
}

func newCtl() *serveCtl {
	c := &serveCtl{opts: safety.Options{}}
	c.srv = dashboard.New(c)
	return c
}

func yamlFor(base string, secs int) string {
	return fmt.Sprintf("name: t\ntarget:\n  base_url: %q\nscenarios:\n  - name: main\n    workload:\n      model: closed\n      vus: 3\n      duration: %ds\n    steps:\n      - name: r\n        http: {path: /}\nthresholds:\n  - {metric: http_req_failed, agg: rate, op: \"<\", value: 0.5}\n", base, secs)
}

func TestServeStartRejectsBadInput(t *testing.T) {
	c := newCtl()
	if err := c.Start(context.Background(), dashboard.RunRequest{}); !errors.Is(err, dashboard.ErrInvalid) {
		t.Fatalf("empty request: %v", err)
	}
	if err := c.Start(context.Background(), dashboard.RunRequest{YAML: "name: ["}); !errors.Is(err, dashboard.ErrInvalid) {
		t.Fatalf("bad yaml: %v", err)
	}
	// non-local target, host typed, but no allowlist on the serve command line
	y := "name: x\ntarget:\n  base_url: \"https://example.org\"\nsafety:\n  i_own_this: true\n  host: \"example.org\"\nscenarios:\n  - name: m\n    workload: {model: closed, vus: 1, duration: 1s}\n    steps:\n      - name: r\n        http: {path: /}\n"
	if err := c.Start(context.Background(), dashboard.RunRequest{YAML: y}); !errors.Is(err, dashboard.ErrRefused) {
		t.Fatalf("non-local without --allow must be refused: %v", err)
	}
	if err := c.Stop(); !errors.Is(err, dashboard.ErrNoRun) {
		t.Fatalf("stop with no run: %v", err)
	}
}

func TestServeRunsAgainstMockAndKeepsResult(t *testing.T) {
	addr := freeAddr(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go mock.Serve(ctx, addr, mock.Options{})
	time.Sleep(300 * time.Millisecond)
	c := newCtl()
	if err := c.Start(context.Background(), dashboard.RunRequest{YAML: yamlFor("http://"+addr, 2)}); err != nil {
		t.Fatal(err)
	}
	if err := c.Start(context.Background(), dashboard.RunRequest{YAML: yamlFor("http://"+addr, 2)}); !errors.Is(err, dashboard.ErrBusy) {
		t.Fatalf("second start must be busy: %v", err)
	}
	deadline := time.After(15 * time.Second)
	for {
		if b, ok := c.Result(); ok {
			if len(b) < 20 {
				t.Fatalf("result too small: %s", b)
			}
			break
		}
		select {
		case <-deadline:
			t.Fatal("no result")
		case <-time.After(100 * time.Millisecond):
		}
	}
	time.Sleep(200 * time.Millisecond)
	if err := c.Stop(); !errors.Is(err, dashboard.ErrNoRun) {
		t.Fatalf("after the run ended: %v", err)
	}
}

func TestEventCodesNoDoubleCount(t *testing.T) {
	st := metrics.NewStore()
	now := time.Now()
	add := func(status int, kind metrics.ErrKind) {
		st.Record(metrics.Sample{Intended: now, Start: now, End: now.Add(time.Millisecond), Status: status, Err: kind})
	}
	for i := 0; i < 5; i++ {
		add(200, metrics.ErrNone)
	}
	for i := 0; i < 3; i++ {
		add(500, metrics.ErrStatus)
	}
	add(404, metrics.ErrStatus)
	add(0, metrics.ErrNetwork)
	add(0, metrics.ErrTimeout)
	add(0, metrics.ErrDropped)
	e := (&serveCtl{}).event(engine.Tick{}, &spec.Test{}, st)
	var sum float64
	for _, v := range e.Codes {
		sum += v
	}
	if e.Codes["fail"] != 3 || e.Codes["5xx"] != 3 || e.Codes["4xx"] != 1 || sum != float64(e.Total) {
		t.Fatalf("codes %v total %d sum %v", e.Codes, e.Total, sum)
	}
}

func TestServeRunsOnWorkersAndPublishesThem(t *testing.T) {
	t.Setenv("CLASSLOAD_TOKEN", ctok)
	urls := startWorkers(t, 3)
	addr := freeAddr(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go mock.Serve(ctx, addr, mock.Options{})
	time.Sleep(300 * time.Millisecond)
	c := newCtl()
	c.workers, c.token = urls, ctok
	web := httptest.NewServer(c.srv.Handler())
	defer web.Close()
	if err := c.Start(context.Background(), dashboard.RunRequest{YAML: yamlFor("http://"+addr, 4)}); err != nil {
		t.Fatal(err)
	}
	var live, final dashboard.Event
	deadline := time.After(25 * time.Second)
	for final.State != "done" {
		select {
		case <-deadline:
			t.Fatalf("no final event: %+v", final)
		case <-time.After(150 * time.Millisecond):
		}
		resp, err := http.Get(web.URL + "/api/state")
		if err != nil {
			t.Fatal(err)
		}
		var e dashboard.Event
		json.NewDecoder(resp.Body).Decode(&e)
		resp.Body.Close()
		if e.State == "running" && len(e.Workers) == 3 && e.Workers[0].VUs > 0 {
			live = e
		}
		if e.State == "done" || e.State == "aborted" {
			final = e
			break
		}
	}
	if final.State != "done" || len(final.Workers) != 3 || final.Total < 100 {
		t.Fatalf("final %+v", final)
	}
	if live.State == "" {
		t.Error("no live event carried the three workers with VUs")
	}
	for _, w := range final.Workers {
		if w.State != "done" || w.Requests == 0 || w.URL == "" {
			t.Errorf("worker row %+v", w)
		}
	}
	if _, ok := c.Result(); !ok {
		t.Error("no result kept")
	}
}

func TestServeNonLoopbackWithoutTokenIsUsageError(t *testing.T) {
	t.Setenv("CLASSLOAD_TOKEN", "")
	var out, errb bytes.Buffer
	code := cmdServe([]string{"--listen", "0.0.0.0:0"}, &out, &errb)
	if code != exitUsage {
		t.Fatalf("exit %d, want %d (%s)", code, exitUsage, errb.String())
	}
	if strings.Contains(out.String(), "dashboard on") {
		t.Fatalf("the banner must not print before the refusal: %q", out.String())
	}
}

func TestServeClusterTokenIsNotTheDashboardToken(t *testing.T) {
	t.Setenv("CLASSLOAD_CLUSTER_TOKEN", "")
	t.Setenv("CLASSLOAD_TOKEN", ctok)
	if _, err := serveClusterToken("", ctok); err == nil {
		t.Fatal("CLASSLOAD_TOKEN alone must not be taken as the cluster token")
	}
	f := filepath.Join(t.TempDir(), "tok")
	os.WriteFile(f, []byte(ctok+"\n"), 0o600)
	if _, err := serveClusterToken(f, ctok); err == nil {
		t.Fatal("same token for dashboard and cluster accepted")
	}
	if tok, err := serveClusterToken(f, "another-dashboard-token"); err != nil || tok != ctok {
		t.Fatalf("%q %v", tok, err)
	}
	t.Setenv("CLASSLOAD_CLUSTER_TOKEN", "cluster-secret-0123456789")
	if tok, err := serveClusterToken("", ctok); err != nil || tok != "cluster-secret-0123456789" {
		t.Fatalf("%q %v", tok, err)
	}
}

func TestServeTestPathStaysInsideCwd(t *testing.T) {
	dir := t.TempDir()
	old, _ := os.Getwd()
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(old)
	os.WriteFile("ok.yaml", []byte("name: x\n"), 0o600)
	if _, err := serveTestPath("ok.yaml"); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"/etc/passwd", "../x.yaml", "/etc/hosts.yaml", "notes.txt"} {
		if _, err := serveTestPath(bad); err == nil {
			t.Errorf("%q must be refused", bad)
		}
	}
}
