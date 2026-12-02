package mock

import (
	"context"
	"net"
	"net/http"
	"net/http/cookiejar"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func serve(t *testing.T, o Options) string {
	t.Helper()
	ln, err := Listen("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = ServeListener(ctx, ln, o); close(done) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Error("ServeListener did not stop after the context ended")
		}
	})
	return "http://" + ln.Addr().String()
}

func TestServeDefaultsToLoopback(t *testing.T) {
	ln, err := Listen(":0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	if ip := ln.Addr().(*net.TCPAddr).IP; !ip.IsLoopback() {
		t.Fatalf("an addr with no host must bind to loopback, got %v", ip)
	}
}

func TestServeStopsWithContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	go func() { errc <- Serve(ctx, "127.0.0.1:0", Options{}) }()
	time.Sleep(50 * time.Millisecond)
	cancel()
	select {
	case err := <-errc:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Serve did not return")
	}
}

func TestSkeletonRoutes(t *testing.T) {
	u := serve(t, Options{})
	c := http.DefaultClient
	if r, b := do(t, c, "GET", u+"/", ""); r.StatusCode != 200 || !strings.Contains(b, "classload mock") {
		t.Fatalf("/: %d %s", r.StatusCode, b)
	}
	if r, _ := do(t, c, "GET", u+"/status/418", ""); r.StatusCode != 418 {
		t.Fatalf("/status/418 gave %d", r.StatusCode)
	}
	if r, _ := do(t, c, "GET", u+"/status/99", ""); r.StatusCode != 400 {
		t.Fatalf("/status/99 gave %d", r.StatusCode)
	}
	r, b := do(t, c, "POST", u+"/echo?x=1", `{"a":1}`, "authorization", "Bearer secret123", "cookie", "sid=abc")
	if r.StatusCode != 200 || !strings.Contains(b, `"bytes":7`) || strings.Contains(b, "secret123") || strings.Contains(b, "sid=abc") {
		t.Fatalf("echo must report the body and redact secrets: %s", b)
	}
	if r, b := do(t, c, "GET", u+"/slow?chunks=3", ""); r.StatusCode != 200 || b != "chunk 1\nchunk 2\nchunk 3\n" {
		t.Fatalf("/slow: %d %q", r.StatusCode, b)
	}
	if r, b := do(t, c, "GET", u+"/m/rest/items/1", ""); r.StatusCode != 200 || !strings.Contains(b, "Item 001") {
		t.Fatalf("/m/rest mount: %d %s", r.StatusCode, b)
	}
}

func TestRegisterLoginGrades(t *testing.T) {
	u := serve(t, Options{})
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar}
	if r, _ := do(t, c, "GET", u+"/grades", ""); r.StatusCode != 401 {
		t.Fatalf("grades without login: %d", r.StatusCode)
	}
	if r, _ := do(t, c, "POST", u+"/register", `{"user":"alice","password":"s3cret"}`); r.StatusCode != 201 {
		t.Fatalf("register: %d", r.StatusCode)
	}
	if r, _ := do(t, c, "POST", u+"/register", `{"user":"alice","password":"other"}`); r.StatusCode != 409 {
		t.Fatalf("duplicate register: %d", r.StatusCode)
	}
	if r, _ := do(t, c, "POST", u+"/register", `{"user":"user5","password":"abcd"}`); r.StatusCode != 409 {
		t.Fatalf("registering a built-in name: %d", r.StatusCode)
	}
	if r, _ := do(t, c, "POST", u+"/login", `{"user":"alice","password":"wrong"}`); r.StatusCode != 401 {
		t.Fatalf("bad password: %d", r.StatusCode)
	}
	if r, _ := do(t, c, "POST", u+"/login", `{"user":"alice","password":"s3cret"}`); r.StatusCode != 200 {
		t.Fatalf("login: %d", r.StatusCode)
	}
	if r, b := do(t, c, "GET", u+"/grades", ""); r.StatusCode != 200 || !strings.Contains(b, `"user":"alice"`) || !strings.Contains(b, "Math") {
		t.Fatalf("grades: %d %s", r.StatusCode, b)
	}
}

func TestOptionsShapeSkeletonRoutes(t *testing.T) {
	// latency
	u := serve(t, Options{Latency: 100 * time.Millisecond})
	t0 := time.Now()
	do(t, http.DefaultClient, "GET", u+"/status/200", "")
	if d := time.Since(t0); d < 95*time.Millisecond || d > 400*time.Millisecond {
		t.Fatalf("100ms latency took %v", d)
	}
	// the mount ignores Options
	t0 = time.Now()
	do(t, http.DefaultClient, "GET", u+"/m/rest/items/1", "")
	if d := time.Since(t0); d > 80*time.Millisecond {
		t.Fatalf("/m/ must not be delayed, took %v", d)
	}
	// error rate
	u = serve(t, Options{ErrorRate: 0.5})
	var bad atomic.Int64
	for i := 0; i < 400; i++ {
		if r, _ := do(t, http.DefaultClient, "GET", u+"/status/200", ""); r.StatusCode == 500 {
			bad.Add(1)
		}
	}
	if bad.Load() < 150 || bad.Load() > 250 {
		t.Fatalf("error rate 0.5 gave %d/400", bad.Load())
	}
	// rate limit: 50 rps, burst 10: an instant burst of 40 is mostly refused
	u = serve(t, Options{RateLimitRPS: 50})
	ok, limited := 0, 0
	for i := 0; i < 40; i++ {
		switch r, _ := do(t, http.DefaultClient, "GET", u+"/status/200", ""); r.StatusCode {
		case 200:
			ok++
		case 429:
			limited++
		}
	}
	if limited < 15 || ok < 10 {
		t.Fatalf("rate limit: ok=%d limited=%d", ok, limited)
	}
	t.Logf("skeleton rate limit 50 rps: %d ok, %d limited of 40 sequential requests", ok, limited)
}

func TestSkeletonWebSocket(t *testing.T) {
	u := serve(t, Options{Latency: 200 * time.Millisecond}) // /ws is not delayed
	w := dialWS(t, u, "/ws")
	w.send(opText, true, []byte("ping me"))
	if op, p := w.recv(t); op != opText || string(p) != "ping me" {
		t.Fatalf("ws echo: %d %q", op, p)
	}
}

func TestEchoReflectsJSONAndTopLevelFlaky(t *testing.T) {
	u := serve(t, Options{})
	_, b := do(t, http.DefaultClient, "POST", u+"/echo?a=1&b=x", `{"n":5,"s":"hi"}`)
	if !strings.Contains(b, `"json":{"n":5,"s":"hi"}`) || !strings.Contains(b, `"a":["1"]`) {
		t.Fatalf("echo should reflect JSON body and query: %s", b)
	}
	if r, _ := do(t, http.DefaultClient, "GET", u+"/flaky?rate=1&code=502", ""); r.StatusCode != 502 {
		t.Fatalf("/flaky at rate 1 gave %d", r.StatusCode)
	}
	if r, _ := do(t, http.DefaultClient, "GET", u+"/flaky?rate=0", ""); r.StatusCode != 200 {
		t.Fatalf("/flaky at rate 0 gave %d", r.StatusCode)
	}
}
