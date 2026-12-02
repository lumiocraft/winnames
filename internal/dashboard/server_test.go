package dashboard

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type fakeCtl struct {
	started *RunRequest
	err     error
	stopped bool
	result  []byte
}

func (f *fakeCtl) Start(_ context.Context, r RunRequest) error {
	if f.err != nil {
		return f.err
	}
	f.started = &r
	return nil
}
func (f *fakeCtl) Stop() error            { f.stopped = true; return f.err }
func (f *fakeCtl) Result() ([]byte, bool) { return f.result, f.result != nil }

func do(h http.Handler, method, path, host, ctype, body string, hdr ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Host = host
	if ctype != "" {
		r.Header.Set("Content-Type", ctype)
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		r.Header.Set(hdr[i], hdr[i+1])
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestIndexAndFavicon(t *testing.T) {
	h := New(&fakeCtl{}).Handler()
	if w := do(h, "GET", "/", "127.0.0.1:7979", "", ""); w.Code != 200 || !strings.Contains(w.Body.String(), "classload") {
		t.Fatalf("index %d", w.Code)
	}
	if do(h, "GET", "/nope", "127.0.0.1:1", "", "").Code != 404 {
		t.Fatal("want 404")
	}
	if do(h, "GET", "/favicon.ico", "localhost:1", "", "").Code != 204 {
		t.Fatal("favicon")
	}
}

func TestHostGuard(t *testing.T) {
	h := New(&fakeCtl{}).Handler()
	for _, host := range []string{"evil.example", "evil.example:80", "192.168.1.5:7979", "127.0.0.1.evil.com"} {
		if c := do(h, "GET", "/api/state", host, "", "").Code; c != 403 {
			t.Fatalf("%s: %d", host, c)
		}
	}
	for _, host := range []string{"localhost:1", "127.0.0.1", "[::1]:9", "LOCALHOST"} {
		if c := do(h, "GET", "/api/state", host, "", "").Code; c != 200 {
			t.Fatalf("%s: %d", host, c)
		}
	}
}

func TestWritesNeedJSONAndSameOrigin(t *testing.T) {
	c := &fakeCtl{}
	h := New(c).Handler()
	body := `{"yaml":"name: x"}`
	if do(h, "POST", "/api/run", "127.0.0.1:1", "text/plain", body).Code != 415 {
		t.Fatal("text/plain must be refused")
	}
	if do(h, "POST", "/api/run", "127.0.0.1:1", "application/json", body, "Origin", "http://evil.example").Code != 403 {
		t.Fatal("cross origin must be refused")
	}
	if do(h, "PUT", "/api/run", "127.0.0.1:1", "application/json", body).Code != 405 {
		t.Fatal("PUT must be refused")
	}
	if c.started != nil {
		t.Fatal("must not have started")
	}
	w := do(h, "POST", "/api/run", "127.0.0.1:1", "application/json", body, "Origin", "http://127.0.0.1:1")
	if w.Code != 200 || c.started == nil || c.started.YAML != "name: x" {
		t.Fatalf("code %d", w.Code)
	}
}

func TestControllerErrorsMapToStatus(t *testing.T) {
	cases := map[error]int{
		ErrBusy: 409,
		fmt.Errorf("%w: host not typed", ErrRefused): 403,
		fmt.Errorf("%w: no steps", ErrInvalid):       422,
		fmt.Errorf("disk full"):                      500,
	}
	for err, want := range cases {
		h := New(&fakeCtl{err: err}).Handler()
		w := do(h, "POST", "/api/run", "localhost:1", "application/json", `{}`)
		if w.Code != want {
			t.Fatalf("%v: %d want %d", err, w.Code, want)
		}
		if !strings.Contains(w.Body.String(), err.Error()) {
			t.Fatalf("reason missing from body: %s", w.Body.String())
		}
	}
}

func TestEmptyBodyAllowedForRunAndStop(t *testing.T) {
	c := &fakeCtl{}
	h := New(c).Handler()
	if do(h, "POST", "/api/run", "localhost:1", "application/json", "").Code != 200 || c.started == nil {
		t.Fatal("run with empty body")
	}
	if do(h, "POST", "/api/stop", "localhost:1", "application/json", "").Code != 200 || !c.stopped {
		t.Fatal("stop")
	}
	if do(h, "POST", "/api/run", "localhost:1", "application/json", "{bad").Code != 400 {
		t.Fatal("bad json")
	}
}

func TestResultAndState(t *testing.T) {
	c := &fakeCtl{}
	s := New(c)
	h := s.Handler()
	if do(h, "GET", "/api/result", "localhost:1", "", "").Code != 404 {
		t.Fatal("result before a run must be 404")
	}
	c.result = []byte(`{"meta":{"Name":"x"}}`)
	if w := do(h, "GET", "/api/result", "localhost:1", "", ""); w.Code != 200 || !strings.Contains(w.Body.String(), `"Name"`) {
		t.Fatal("result")
	}
	if w := do(h, "GET", "/api/state", "localhost:1", "", ""); !strings.Contains(w.Body.String(), `"idle"`) {
		t.Fatal("state before any event should be idle: " + w.Body.String())
	}
	s.Publish(Event{State: "running", RPS: 7})
	if w := do(h, "GET", "/api/state", "localhost:1", "", ""); !strings.Contains(w.Body.String(), `"rps":7`) {
		t.Fatal("state after publish: " + w.Body.String())
	}
}

func TestSSEReplayAndLive(t *testing.T) {
	s := New(&fakeCtl{})
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	s.Publish(Event{Elapsed: 1, State: "running"})
	resp, err := http.Get(srv.URL + "/events")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatal(resp.Header.Get("Content-Type"))
	}
	rd := bufio.NewReader(resp.Body)
	read := func() string {
		ch := make(chan string, 1)
		go func() { l, _ := rd.ReadString('\n'); ch <- l }()
		select {
		case l := <-ch:
			return l
		case <-time.After(3 * time.Second):
			t.Fatal("timeout")
			return ""
		}
	}
	if l := read(); !strings.Contains(l, `"elapsed":1`) {
		t.Fatalf("replay missing: %q", l)
	}
	read()
	time.Sleep(50 * time.Millisecond)
	s.Publish(Event{Elapsed: 2, State: "running"})
	if l := read(); !strings.Contains(l, `"elapsed":2`) {
		t.Fatalf("live event missing: %q", l)
	}
}

func TestSlowSubscriberDoesNotBlockPublish(t *testing.T) {
	s := New(&fakeCtl{})
	_, _, done := s.subscribe()
	defer done()
	fin := make(chan struct{})
	go func() {
		for i := 0; i < 1000; i++ {
			s.Publish(Event{Elapsed: float64(i)})
		}
		close(fin)
	}()
	select {
	case <-fin:
	case <-time.After(2 * time.Second):
		t.Fatal("Publish blocked")
	}
}

func TestListenAndServeStopsOnCancel(t *testing.T) {
	s := New(&fakeCtl{})
	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	go func() { errc <- s.ListenAndServe(ctx, "127.0.0.1:0") }()
	time.Sleep(100 * time.Millisecond)
	cancel()
	select {
	case err := <-errc:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("did not stop")
	}
}

func TestIsLocalHost(t *testing.T) {
	for h, want := range map[string]bool{"localhost": true, "127.0.0.1": true, "::1": true, "[::1]": true, "example.org": false, "10.0.0.1": false, "127.0.0.1.evil.com": false} {
		if IsLocalHost(h) != want {
			t.Errorf("%s", h)
		}
	}
}

func TestSecurityHeaders(t *testing.T) {
	s := New(nil)
	rr := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/", nil)
	req.Host = "localhost:8080"
	s.Handler().ServeHTTP(rr, req)
	if rr.Header().Get("X-Frame-Options") != "DENY" || !strings.Contains(rr.Header().Get("Content-Security-Policy"), "frame-ancestors 'none'") {
		t.Errorf("missing clickjacking/CSP headers: %v", rr.Header())
	}
}

func TestTokenRequiredOffLoopback(t *testing.T) {
	s := New(nil)
	if err := s.ListenAndServe(context.Background(), "0.0.0.0:0"); err == nil {
		t.Fatal("a non-loopback bind without a token must be refused")
	}
	s.Token = "secret"
	h := s.withAuth(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	if rec.Code != 401 {
		t.Fatalf("no token: %d", rec.Code)
	}
	rq := httptest.NewRequest("GET", "/", nil)
	rq.Header.Set("Authorization", "Bearer secret")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, rq)
	if rec.Code != 200 {
		t.Fatalf("with token: %d", rec.Code)
	}
}

type adjCtl struct {
	fakeCtl
	got int
	err error
}

func (a *adjCtl) Adjust(v int) error { a.got = v; return a.err }

func TestAdjustUnsupportedAndSupported(t *testing.T) {
	if c := do(New(&fakeCtl{}).Handler(), "POST", "/api/adjust", "localhost:1", "application/json", `{"vus":5}`).Code; c != 501 {
		t.Fatalf("engine without Adjuster must answer 501, got %d", c)
	}
	a := &adjCtl{}
	h := New(a).Handler()
	if c := do(h, "POST", "/api/adjust", "localhost:1", "application/json", `{"vus":40}`).Code; c != 200 || a.got != 40 {
		t.Fatalf("%d %d", c, a.got)
	}
	for _, body := range []string{``, `{}`, `{"vus":0}`, `{"vus":-3}`, `nope`} {
		if c := do(h, "POST", "/api/adjust", "localhost:1", "application/json", body).Code; c != 400 {
			t.Fatalf("%q: %d", body, c)
		}
	}
	a.err = fmt.Errorf("%w: over the VU cap", ErrRefused)
	if c := do(h, "POST", "/api/adjust", "localhost:1", "application/json", `{"vus":99999}`).Code; c != 403 {
		t.Fatalf("%d", c)
	}
	if c := do(h, "POST", "/api/adjust", "evil.example", "application/json", `{"vus":5}`).Code; c != 403 {
		t.Fatalf("host guard %d", c)
	}
}

func TestEventWorkersAndGeneratorJSON(t *testing.T) {
	b, _ := json.Marshal(Event{State: "running"})
	for _, k := range []string{"workers", "gen_cpu", "gen_rss_mb", "gen_fds", "saturated"} {
		if strings.Contains(string(b), k) {
			t.Fatalf("%s must be absent when the engine does not report it: %s", k, b)
		}
	}
	cpu, fds := 0.0, 0
	b, _ = json.Marshal(Event{Workers: []WorkerLive{{ID: "w1", State: "lost", SkewFlag: true}}, GenCPU: &cpu, GenFDs: &fds, Saturated: true, SaturateWhy: "cpu"})
	for _, k := range []string{`"workers":[`, `"state":"lost"`, `"skew_flag":true`, `"gen_cpu":0`, `"gen_fds":0`, `"saturated":true`} {
		if !strings.Contains(string(b), k) {
			t.Fatalf("missing %s in %s", k, b)
		}
	}
}

func TestEventErrorsAndP999JSON(t *testing.T) {
	b, _ := json.Marshal(Event{State: "running"})
	if strings.Contains(string(b), "errors") || strings.Contains(string(b), "p99_9") {
		t.Fatalf("absent when unreported: %s", b)
	}
	b, _ = json.Marshal(Event{Errors: map[string]int64{"dial": 3, "timeout": 1}, P999: 812.5})
	if !strings.Contains(string(b), `"errors":{"dial":3,"timeout":1}`) || !strings.Contains(string(b), `"p99_9":812.5`) {
		t.Fatalf("%s", b)
	}
}
