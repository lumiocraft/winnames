package wsx

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/lumiocraft/classload/internal/httpx"
	"github.com/lumiocraft/classload/internal/metrics"
	"github.com/lumiocraft/classload/internal/mock"
	"github.com/lumiocraft/classload/internal/proto"
	"github.com/lumiocraft/classload/internal/spec"
)

func allowLocal(h string) bool { return strings.HasPrefix(h, "127.0.0.1") }

func sess() *proto.Session { return proto.NewSession(1, nil) }

func step(w spec.WSStep) spec.Step { return spec.Step{Protocol: "ws", WS: &w} }

func do(tr *Transport, s *proto.Session, base string, w spec.WSStep) proto.Response {
	return tr.Do(context.Background(), s, base, step(w))
}

func wsServer(t *testing.T) string {
	t.Helper()
	s, err := mock.Start("127.0.0.1", mock.SuiteOptions{}, mock.WebSocket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s.URL(mock.WebSocket)
}

func newTr(o Options) *Transport {
	if o.AllowHost == nil {
		o.AllowHost = allowLocal
	}
	return New(o)
}

func TestEchoTextRoundTrip(t *testing.T) {
	base := wsServer(t)
	tr := newTr(Options{})
	s := sess()
	defer tr.Close(s)
	c := do(tr, s, base, spec.WSStep{Action: "connect", Path: "/ws"})
	if c.Err != metrics.ErrNone || c.Status != 101 || c.Header.Get("Upgrade") == "" {
		t.Fatalf("connect: %+v", c)
	}
	sd := do(tr, s, base, spec.WSStep{Action: "send", Message: `{"hi":"there"}`})
	if sd.Err != metrics.ErrNone || sd.Status != 200 || sd.BytesOut < 14 {
		t.Fatalf("send: %+v", sd)
	}
	ex := do(tr, s, base, spec.WSStep{Action: "expect", Timeout: spec.Duration(2 * time.Second)})
	if ex.Err != metrics.ErrNone || string(ex.Body) != `{"hi":"there"}` || ex.Header.Get("Opcode") != "text" {
		t.Fatalf("expect: %+v", ex)
	}
	// the round trip is measured from the send, not from the start of the wait
	if !ex.Start.Equal(sd.Start) {
		t.Fatalf("expect should start at the send: send=%v expect start=%v", sd.Start, ex.Start)
	}
	// a second expect with nothing sent in between waits on its own clock
	do(tr, s, base, spec.WSStep{Action: "send", Message: "again"})
	do(tr, s, base, spec.WSStep{Action: "expect"})
	cl := do(tr, s, base, spec.WSStep{Action: "close"})
	if cl.Err != metrics.ErrNone || cl.Status != 200 {
		t.Fatalf("close: %+v", cl)
	}
	if after := do(tr, s, base, spec.WSStep{Action: "send", Message: "x"}); after.Err == metrics.ErrNone {
		t.Fatal("send after close must fail")
	}
}

func TestBinaryAndExpectText(t *testing.T) {
	base := wsServer(t)
	tr := newTr(Options{})
	s := sess()
	defer tr.Close(s)
	do(tr, s, base, spec.WSStep{Action: "connect", Path: "/ws"})
	raw := []byte{0, 1, 2, 250, 255}
	do(tr, s, base, spec.WSStep{Action: "send", Binary: true, Message: base64.StdEncoding.EncodeToString(raw)})
	ex := do(tr, s, base, spec.WSStep{Action: "expect"})
	if string(ex.Body) != string(raw) || ex.Header.Get("Opcode") != "binary" {
		t.Fatalf("%+v", ex)
	}
	if r := do(tr, s, base, spec.WSStep{Action: "send", Binary: true, Message: "***not base64***"}); r.Err == metrics.ErrNone {
		t.Fatal("bad base64 accepted")
	}
	do(tr, s, base, spec.WSStep{Action: "send", Message: "hello world"})
	if r := do(tr, s, base, spec.WSStep{Action: "expect", Message: "nope"}); r.Err != metrics.ErrCheck {
		t.Fatalf("expected text mismatch to be a check failure: %+v", r)
	}
}

func TestPushStreamAndTimeout(t *testing.T) {
	base := wsServer(t)
	tr := newTr(Options{})
	s := sess()
	defer tr.Close(s)
	do(tr, s, base, spec.WSStep{Action: "connect", Path: "/ws/ticker?ms=30"})
	var last string
	for i := 0; i < 3; i++ {
		r := do(tr, s, base, spec.WSStep{Action: "expect", Timeout: spec.Duration(2 * time.Second)})
		if r.Err != metrics.ErrNone || !strings.Contains(string(r.Body), fmt.Sprintf(`"seq":%d`, i+1)) {
			t.Fatalf("tick %d: %+v", i+1, r)
		}
		last = string(r.Body)
	}
	_ = last
	// a socket that is quiet longer than the timeout
	do(tr, s, base, spec.WSStep{Action: "close"})
	s2 := sess()
	defer tr.Close(s2)
	do(tr, s2, base, spec.WSStep{Action: "connect", Path: "/ws"})
	r := do(tr, s2, base, spec.WSStep{Action: "expect", Timeout: spec.Duration(150 * time.Millisecond)})
	if r.Err != metrics.ErrTimeout {
		t.Fatalf("want timeout, got %+v", r)
	}
	if d := r.End.Sub(r.Start); d < 140*time.Millisecond || d > time.Second {
		t.Fatalf("timeout took %v", d)
	}
}

func TestServerCloseIsReported(t *testing.T) {
	base := wsServer(t)
	tr := newTr(Options{})
	s := sess()
	defer tr.Close(s)
	do(tr, s, base, spec.WSStep{Action: "connect", Path: "/ws/slowclose?ms=100"})
	do(tr, s, base, spec.WSStep{Action: "send", Message: "once"})
	if r := do(tr, s, base, spec.WSStep{Action: "expect"}); string(r.Body) != "once" {
		t.Fatalf("%+v", r)
	}
	r := do(tr, s, base, spec.WSStep{Action: "expect", Timeout: spec.Duration(2 * time.Second)})
	if r.Err == metrics.ErrNone || !strings.Contains(r.ErrMsg, "1000") {
		t.Fatalf("server close not reported with its code: %+v", r)
	}
}

func TestStepsNeedConnect(t *testing.T) {
	tr := newTr(Options{})
	for _, a := range []string{"send", "expect"} {
		if r := do(tr, sess(), "http://127.0.0.1:1", spec.WSStep{Action: a, Message: "x"}); r.Err == metrics.ErrNone || !strings.Contains(r.ErrMsg, "connect") {
			t.Errorf("%s without connect: %+v", a, r)
		}
	}
	if r := do(tr, sess(), "http://127.0.0.1:1", spec.WSStep{Action: "dance"}); r.Err == metrics.ErrNone {
		t.Fatal("unknown action accepted")
	}
	if r := do(tr, sess(), "http://127.0.0.1:1", spec.WSStep{Action: "close"}); r.Err != metrics.ErrNone {
		t.Fatal("close with nothing open is not an error")
	}
}

func TestHostNotAllowedIsRefused(t *testing.T) {
	var cb atomic.Int64
	tr := New(Options{AllowHost: func(string) bool { return false }, OnRefuse: func() { cb.Add(1) }})
	for _, p := range []string{"ws://victim.example.net/ws", "wss://duoforge.online/ws", "https://victim.example.net/ws"} {
		if r := do(tr, sess(), "http://127.0.0.1:1", spec.WSStep{Action: "connect", Path: p}); r.Err == metrics.ErrNone {
			t.Errorf("%s was dialled", p)
		}
	}
	if tr.Refused() != 3 || cb.Load() != 3 {
		t.Fatalf("refused=%d callback=%d", tr.Refused(), cb.Load())
	}
}

func TestDialControlIsUsed(t *testing.T) {
	base := wsServer(t)
	var seen atomic.Value
	ctl := func(n, a string, _ syscall.RawConn) error { seen.Store(a); return fmt.Errorf("blocked by control") }
	tr := newTr(Options{Control: ctl})
	r := do(tr, sess(), base, spec.WSStep{Action: "connect", Path: "/ws"})
	if r.Err == metrics.ErrNone || seen.Load() == nil {
		t.Fatalf("dial control bypassed: %+v", r)
	}
	// resolve overrides still go through the control, with the final IP
	tr = newTr(Options{Control: ctl, Resolve: map[string]string{"example.test": "127.0.0.1"}, AllowHost: func(string) bool { return true }})
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(base, "http://"))
	do(tr, sess(), base, spec.WSStep{Action: "connect", Path: "ws://example.test:" + port + "/ws"})
	if seen.Load() != "127.0.0.1:"+port {
		t.Fatalf("control saw %v", seen.Load())
	}
}

func TestHandshakeNot101(t *testing.T) {
	base := wsServer(t)
	r := do(newTr(Options{}), sess(), base, spec.WSStep{Action: "connect", Path: "/healthz"})
	if r.Err != metrics.ErrStatus || r.Status < 400 {
		t.Fatalf("%+v", r)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "http://victim.example.net/", 302) }))
	defer srv.Close()
	r = do(newTr(Options{}), sess(), srv.URL, spec.WSStep{Action: "connect", Path: "/"})
	if r.Err != metrics.ErrStatus {
		t.Fatalf("redirect must not be followed: %+v", r)
	}
	// the 302 must not leave the status below 400 unnoticed
	if r.Status != 302 && r.Status < 400 {
		t.Fatalf("status %d", r.Status)
	}
}

func TestMessageLimit(t *testing.T) {
	base := wsServer(t)
	tr := newTr(Options{MaxMessage: 1024})
	s := sess()
	defer tr.Close(s)
	do(tr, s, base, spec.WSStep{Action: "connect", Path: "/ws"})
	do(tr, s, base, spec.WSStep{Action: "send", Message: strings.Repeat("x", 4000)})
	r := do(tr, s, base, spec.WSStep{Action: "expect"})
	if r.Err == metrics.ErrNone || !strings.Contains(r.ErrMsg, "limit") {
		t.Fatalf("%+v", r)
	}
}

func TestWSSAndTLSOptions(t *testing.T) {
	ts, err := mock.StartTLS("127.0.0.1:0", mock.Options{}, mock.TLSOptions{HTTP1Only: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ts.Close()
	cfg, _ := ts.Material.ClientConfig(false)
	tr := newTr(Options{TLSConfig: cfg})
	s := sess()
	defer tr.Close(s)
	if c := do(tr, s, ts.URL, spec.WSStep{Action: "connect", Path: "/ws"}); c.Err != metrics.ErrNone {
		t.Fatalf("wss: %+v", c)
	}
	do(tr, s, ts.URL, spec.WSStep{Action: "send", Message: "secure"})
	if r := do(tr, s, ts.URL, spec.WSStep{Action: "expect"}); string(r.Body) != "secure" {
		t.Fatalf("%+v", r)
	}
	// private CA not trusted without the config
	if c := do(newTr(Options{}), sess(), ts.URL, spec.WSStep{Action: "connect", Path: "/ws"}); c.Err == metrics.ErrNone {
		t.Fatal("untrusted CA accepted")
	}
	if c := do(newTr(Options{InsecureSkipVerify: true}), sess(), ts.URL, spec.WSStep{Action: "connect", Path: "/ws"}); c.Err != metrics.ErrNone {
		t.Fatalf("insecure_skip_verify: %+v", c)
	}
}

func TestMTLSWithHTTPXOptions(t *testing.T) {
	ts, err := mock.StartTLS("127.0.0.1:0", mock.Options{}, mock.TLSOptions{HTTP1Only: true, ClientAuth: mock.ClientAuthRequired}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ts.Close()
	dir := t.TempDir()
	m := ts.Material
	for n, b := range map[string][]byte{"ca.pem": m.CAPEM, "c.pem": m.ClientCertPEM, "k.pem": m.ClientKeyPEM} {
		os.WriteFile(filepath.Join(dir, n), b, 0o600)
	}
	ho, err := httpx.FromTest(&spec.Test{BaseDir: dir, Target: spec.Target{TLS: &spec.TLS{CAFile: "ca.pem", CertFile: "c.pem", KeyFile: "k.pem"}}})
	if err != nil {
		t.Fatal(err)
	}
	tr := newTr(Options{TLSConfig: ho.TLSConfig})
	s := sess()
	defer tr.Close(s)
	if c := do(tr, s, ts.URL, spec.WSStep{Action: "connect", Path: "/ws"}); c.Err != metrics.ErrNone {
		t.Fatalf("mTLS websocket: %+v", c)
	}
}

func TestAuthorizeHeaderAndScrubbing(t *testing.T) {
	var got atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.Store(r.Header.Get("Authorization"))
		http.Error(w, "denied for Bearer tok-123456", 401)
	}))
	defer srv.Close()
	ho, err := httpx.FromTest(&spec.Test{Auth: &spec.Auth{Kind: "bearer", Token: "tok-123456"}})
	if err != nil {
		t.Fatal(err)
	}
	ho.AllowHost = allowLocal
	h := httpx.New(ho)
	tr := newTr(Options{Authorize: h.AuthorizeRequest, Secrets: h.Secrets})
	r := do(tr, sess(), srv.URL, spec.WSStep{Action: "connect", Path: "/"})
	if got.Load() != "Bearer tok-123456" || r.Status != 401 || r.Err != metrics.ErrStatus {
		t.Fatalf("auth header %v, resp %+v", got.Load(), r)
	}
	if strings.Contains(r.ErrMsg, "tok-123456") {
		t.Fatal("secret in error message")
	}
	// an unrelated host gets no credentials
	got.Store("")
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.Store(r.Header.Get("Authorization"))
		w.WriteHeader(400)
	}))
	defer other.Close()
	do(tr, sess(), srv.URL, spec.WSStep{Action: "connect", Path: strings.Replace(other.URL, "http", "ws", 1) + "/"})
	if got.Load() != "" {
		t.Fatal("credentials sent to a second host")
	}
}

func TestManyVUsInParallel(t *testing.T) {
	base := wsServer(t)
	tr := newTr(Options{})
	var wg sync.WaitGroup
	var bad atomic.Int64
	for i := 0; i < 60; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			s := proto.NewSession(i, nil)
			defer tr.Close(s)
			if do(tr, s, base, spec.WSStep{Action: "connect", Path: "/ws"}).Err != metrics.ErrNone {
				bad.Add(1)
				return
			}
			for j := 0; j < 20; j++ {
				msg := fmt.Sprintf("vu%d-msg%d", i, j)
				do(tr, s, base, spec.WSStep{Action: "send", Message: msg})
				if r := do(tr, s, base, spec.WSStep{Action: "expect"}); string(r.Body) != msg {
					bad.Add(1)
				}
			}
		}(i)
	}
	wg.Wait()
	if bad.Load() != 0 {
		t.Fatalf("%d bad exchanges", bad.Load())
	}
}

// --- frame level, with a hand-written server ---

func serverFrame(op byte, fin bool, payload []byte, mask bool, rsv byte) []byte {
	b := []byte{op | rsv}
	if fin {
		b[0] |= 0x80
	}
	ml := byte(0)
	if mask {
		ml = 0x80
	}
	switch n := len(payload); {
	case n < 126:
		b = append(b, ml|byte(n))
	case n <= 0xFFFF:
		b = append(b, ml|126, byte(n>>8), byte(n))
	default:
		b = append(b, ml|127)
		b = binary.BigEndian.AppendUint64(b, uint64(n))
	}
	if mask {
		b = append(b, 1, 2, 3, 4)
	}
	return append(b, payload...)
}

func pipeConn(t *testing.T, frames ...[]byte) (*conn, net.Conn) {
	cl, sv := net.Pipe()
	t.Cleanup(func() { cl.Close(); sv.Close() })
	go func() {
		for _, f := range frames {
			sv.Write(f)
		}
	}()
	return &conn{c: cl, br: bufio.NewReader(cl), max: 1 << 20}, sv
}

func TestFrameFragmentationAndPing(t *testing.T) {
	c, sv := pipeConn(t,
		serverFrame(opPing, true, []byte("p"), false, 0),
		serverFrame(opText, false, []byte("hel"), false, 0),
		serverFrame(opPong, true, nil, false, 0),
		serverFrame(opCont, false, []byte("lo "), false, 0),
		serverFrame(opCont, true, []byte("wörld"), false, 0),
	)
	got := make(chan []byte, 1)
	go func() { // the ping must be answered with a masked pong
		br := bufio.NewReader(sv)
		h, _ := br.Peek(2)
		if h[0] != 0x80|opPong || h[1]&0x80 == 0 {
			got <- []byte("bad pong header")
			return
		}
		got <- nil
	}()
	msg, bin, err := c.readMessage()
	if err != nil || bin || string(msg) != "hello wörld" {
		t.Fatalf("%q %v %v", msg, bin, err)
	}
	if g := <-got; g != nil {
		t.Fatal(string(g))
	}
}

func TestFrameProtocolErrors(t *testing.T) {
	cases := map[string][]byte{
		"masked server frame": serverFrame(opText, true, []byte("x"), true, 0),
		"reserved bits":       serverFrame(opText, true, []byte("x"), false, 0x40),
		"bad utf8":            serverFrame(opText, true, []byte{0xff, 0xfe}, false, 0),
		"fragmented control":  serverFrame(opPing, false, nil, false, 0),
		"stray continuation":  serverFrame(opCont, true, []byte("x"), false, 0),
		"unknown opcode":      serverFrame(0x3, true, nil, false, 0),
	}
	for name, f := range cases {
		c, sv := pipeConn(t, f)
		go func() { buf := make([]byte, 64); sv.Read(buf) }() // swallow any close frame we send back
		if _, _, err := c.readMessage(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// oversize message
	c, _ := pipeConn(t, serverFrame(opBin, true, make([]byte, 3000), false, 0))
	c.max = 1000
	if _, _, err := c.readMessage(); err == nil || !strings.Contains(err.Error(), "limit") {
		t.Fatalf("oversize: %v", err)
	}
}

func TestCloseFrameCarriesCode(t *testing.T) {
	c, sv := pipeConn(t, serverFrame(opClose, true, append([]byte{0x03, 0xE9}, "going away"...), false, 0))
	go func() { buf := make([]byte, 64); sv.Read(buf) }()
	_, _, err := c.readMessage()
	ce, ok := err.(*closeError)
	if !ok || ce.code != 1001 || ce.reason != "going away" || !c.dead.Load() {
		t.Fatalf("%v", err)
	}
}

func TestThinkTimeIsNotLatency(t *testing.T) {
	base := wsServer(t)
	tr := newTr(Options{})
	s := sess()
	defer tr.Close(s)
	do(tr, s, base, spec.WSStep{Action: "connect", Path: "/ws"})
	do(tr, s, base, spec.WSStep{Action: "send", Message: "ping"})
	time.Sleep(400 * time.Millisecond) // the VU "thinks" while the echo has already arrived
	ex := do(tr, s, base, spec.WSStep{Action: "expect"})
	if string(ex.Body) != "ping" {
		t.Fatalf("%+v", ex)
	}
	if rtt := ex.End.Sub(ex.Start); rtt > 100*time.Millisecond {
		t.Fatalf("round trip %v includes think time", rtt)
	}
}

func TestTimeoutKeepsSocketInSync(t *testing.T) {
	base := wsServer(t)
	tr := newTr(Options{})
	s := sess()
	defer tr.Close(s)
	do(tr, s, base, spec.WSStep{Action: "connect", Path: "/ws/ticker?ms=400"})
	if r := do(tr, s, base, spec.WSStep{Action: "expect", Timeout: spec.Duration(50 * time.Millisecond)}); r.Err != metrics.ErrTimeout {
		t.Fatalf("%+v", r)
	}
	r := do(tr, s, base, spec.WSStep{Action: "expect", Timeout: spec.Duration(2 * time.Second)})
	if r.Err != metrics.ErrNone || !strings.Contains(string(r.Body), `"seq":1`) {
		t.Fatalf("the message after a timeout was lost: %+v", r)
	}
}
