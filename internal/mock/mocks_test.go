package mock

import (
	"bufio"
	"bytes"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func start(t *testing.T, o SuiteOptions, kinds ...Kind) *Suite {
	t.Helper()
	s, err := Start("127.0.0.1", o, kinds...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

func do(t *testing.T, c *http.Client, method, url, body string, hdr ...string) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequest(method, url, strings.NewReader(body))
	if body != "" {
		req.Header.Set("content-type", "application/json")
	}
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

func TestRefusesNonLoopback(t *testing.T) {
	for _, h := range []string{"0.0.0.0", "192.168.1.5", "example.com", "::"} {
		if s, err := Start(h, SuiteOptions{}); err == nil {
			s.Close()
			t.Fatalf("Start(%q) should be refused", h)
		}
	}
}

func TestRESTCrud(t *testing.T) {
	s := start(t, SuiteOptions{}, REST)
	c, u := http.DefaultClient, s.URL(REST)
	resp, body := do(t, c, "GET", u+"/items?limit=5&offset=10", "")
	var page []item
	_ = json.Unmarshal([]byte(body), &page)
	if resp.StatusCode != 200 || len(page) != 5 || page[0].ID != 11 || resp.Header.Get("x-total-count") != "100" {
		t.Fatalf("paging wrong: %d %d %v %s", resp.StatusCode, len(page), page, resp.Header.Get("x-total-count"))
	}
	if r, _ := do(t, c, "GET", u+"/items?limit=0", ""); r.StatusCode != 422 {
		t.Fatalf("limit=0 should be 422, got %d", r.StatusCode)
	}
	r, body := do(t, c, "POST", u+"/items", `{"name":"New","price":9.5}`)
	if r.StatusCode != 201 || r.Header.Get("location") != "/items/101" {
		t.Fatalf("create: %d %s %s", r.StatusCode, r.Header.Get("location"), body)
	}
	if r, _ := do(t, c, "POST", u+"/items", `{"id":101,"name":"Dup"}`); r.StatusCode != 409 {
		t.Fatalf("duplicate id should be 409, got %d", r.StatusCode)
	}
	if r, _ := do(t, c, "POST", u+"/items", `{"name":""}`); r.StatusCode != 422 {
		t.Fatalf("empty name should be 422, got %d", r.StatusCode)
	}
	if r, _ := do(t, c, "POST", u+"/items", `{bad`); r.StatusCode != 400 {
		t.Fatalf("bad json should be 400, got %d", r.StatusCode)
	}
	if r, _ := do(t, c, "PUT", u+"/items/101", `{"name":"Renamed","price":1}`); r.StatusCode != 200 {
		t.Fatalf("put: %d", r.StatusCode)
	}
	r, _ = do(t, c, "GET", u+"/items/101", "")
	etag := r.Header.Get("etag")
	if r2, _ := do(t, c, "GET", u+"/items/101", "", "if-none-match", etag); r2.StatusCode != 304 {
		t.Fatalf("etag should give 304, got %d", r2.StatusCode)
	}
	if r, _ := do(t, c, "DELETE", u+"/items/101", ""); r.StatusCode != 204 {
		t.Fatalf("delete: %d", r.StatusCode)
	}
	if r, _ := do(t, c, "GET", u+"/items/101", ""); r.StatusCode != 404 {
		t.Fatalf("deleted item should be 404, got %d", r.StatusCode)
	}
	do(t, c, "POST", u+"/__reset", "")
	if r, _ := do(t, c, "GET", u+"/items/101", ""); r.StatusCode != 404 {
		t.Fatal("reset should restore the seed")
	}
}

func TestAuthSessionsAreSeparate(t *testing.T) {
	s := start(t, SuiteOptions{SessionTTL: 300 * time.Millisecond}, Auth)
	u := s.URL(Auth)
	jarA, _ := cookiejar.New(nil)
	jarB, _ := cookiejar.New(nil)
	a, b := &http.Client{Jar: jarA}, &http.Client{Jar: jarB}
	if r, _ := do(t, a, "GET", u+"/me", ""); r.StatusCode != 401 {
		t.Fatalf("/me without login should be 401, got %d", r.StatusCode)
	}
	if r, _ := do(t, a, "POST", u+"/login", `{"user":"user1","password":"nope"}`); r.StatusCode != 401 {
		t.Fatal("wrong password should be 401")
	}
	do(t, a, "POST", u+"/login", `{"user":"user1","password":"password"}`)
	do(t, b, "POST", u+"/login", `{"user":"user2","password":"password"}`)
	do(t, a, "POST", u+"/cart/add", `{"sku":"x","qty":3}`)
	_, ca := do(t, a, "GET", u+"/cart", "")
	_, cb := do(t, b, "GET", u+"/cart", "")
	if !strings.Contains(ca, `"count":3`) || !strings.Contains(cb, `"count":0`) || !strings.Contains(cb, "user2") {
		t.Fatalf("carts must be per session: a=%s b=%s", ca, cb)
	}
	if r, _ := do(t, a, "GET", u+"/admin", ""); r.StatusCode != 403 {
		t.Fatalf("non-admin should be 403, got %d", r.StatusCode)
	}
	// bearer token works without cookies
	_, lb := do(t, http.DefaultClient, "POST", u+"/login", `{"user":"admin","password":"admin"}`)
	var tok struct{ Token string }
	_ = json.Unmarshal([]byte(lb), &tok)
	if r, _ := do(t, http.DefaultClient, "GET", u+"/admin", "", "authorization", "Bearer "+tok.Token); r.StatusCode != 200 {
		t.Fatalf("bearer admin should be 200, got %d", r.StatusCode)
	}
	time.Sleep(400 * time.Millisecond)
	if r, body := do(t, a, "GET", u+"/me", ""); r.StatusCode != 401 || !strings.Contains(body, "expired") {
		t.Fatalf("session should expire: %d %s", r.StatusCode, body)
	}
}

func TestSlowDelaysAreReal(t *testing.T) {
	s := start(t, SuiteOptions{}, Slow)
	u := s.URL(Slow)
	t0 := time.Now()
	do(t, http.DefaultClient, "GET", u+"/slow?ms=150", "")
	if d := time.Since(t0); d < 145*time.Millisecond || d > 400*time.Millisecond {
		t.Fatalf("fixed delay took %v", d)
	}
	// long tail: the server reports the delay it chose, so client connection setup
	// under the race detector does not skew the distribution
	var mu sync.Mutex
	var lat []float64
	var wg sync.WaitGroup
	sem := make(chan struct{}, 50)
	for i := 0; i < 600; i++ {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			resp, err := http.Get(u + "/slow/longtail?p50=10&p99=400")
			if err == nil {
				io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
				ms, _ := strconv.ParseFloat(resp.Header.Get("x-delay-ms"), 64)
				mu.Lock()
				lat = append(lat, ms)
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	sort.Float64s(lat)
	p50, p99 := lat[len(lat)/2], lat[len(lat)*99/100]
	t.Logf("longtail n=%d p50=%.0fms p99=%.0fms max=%.0fms", len(lat), p50, p99, lat[len(lat)-1])
	if p50 < 5 || p50 > 20 || p99 < 250 || p99 > 600 {
		t.Fatalf("long tail shape wrong: p50=%v p99=%v", p50, p99)
	}
}

func TestSlowBodyRate(t *testing.T) {
	s := start(t, SuiteOptions{}, Slow)
	t0 := time.Now()
	_, body := do(t, http.DefaultClient, "GET", s.URL(Slow)+"/slow/body?bytes=20000&bps=40000", "")
	d := time.Since(t0)
	if len(body) != 20000 || d < 400*time.Millisecond || d > 900*time.Millisecond {
		t.Fatalf("20000 bytes at 40000 B/s: got %d bytes in %v", len(body), d)
	}
}

func TestSlowStreamAndHangCancel(t *testing.T) {
	s := start(t, SuiteOptions{MaxDelay: 5 * time.Second}, Slow)
	_, body := do(t, http.DefaultClient, "GET", s.URL(Slow)+"/slow/stream?chunks=3&ms=20", "")
	if body != "chunk 1\nchunk 2\nchunk 3\n" {
		t.Fatalf("stream body %q", body)
	}
	c := &http.Client{Timeout: 200 * time.Millisecond}
	t0 := time.Now()
	if _, err := c.Get(s.URL(Slow) + "/slow/hang"); err == nil {
		t.Fatal("hang should time the client out")
	}
	if time.Since(t0) > time.Second {
		t.Fatal("client timeout took too long")
	}
}

func TestFlakyRatesAndDeterminism(t *testing.T) {
	count := func(seed uint64) (fails int, seq string) {
		s := start(t, SuiteOptions{Seed: seed}, Flaky)
		var sb strings.Builder
		for i := 0; i < 500; i++ {
			r, _ := do(t, http.DefaultClient, "GET", s.URL(Flaky)+"/flaky?rate=0.3&code=502", "")
			if r.StatusCode == 502 {
				fails++
				sb.WriteByte('x')
			} else {
				sb.WriteByte('.')
			}
		}
		return fails, sb.String()
	}
	f1, s1 := count(7)
	f2, s2 := count(7)
	if f1 < 110 || f1 > 190 {
		t.Fatalf("rate 0.3 over 500 requests gave %d failures", f1)
	}
	if s1 != s2 || f1 != f2 {
		t.Fatal("same seed should give the same failure sequence")
	}
	t.Logf("flaky rate=0.3: %d/500 failed (%.1f%%)", f1, float64(f1)/5)
}

func TestFlakyNthDropTruncateBadJSON(t *testing.T) {
	s := start(t, SuiteOptions{}, Flaky)
	u := s.URL(Flaky)
	fails := 0
	for i := 1; i <= 10; i++ {
		if r, _ := do(t, http.DefaultClient, "GET", u+"/flaky/nth?n=5", ""); r.StatusCode == 500 {
			fails++
			if i%5 != 0 {
				t.Fatalf("request %d should not fail", i)
			}
		}
	}
	if fails != 2 {
		t.Fatalf("expected 2 failures in 10, got %d", fails)
	}
	if _, err := http.Get(u + "/flaky/drop?rate=1"); err == nil {
		t.Fatal("drop at rate 1 should break the connection")
	}
	resp, err := http.Get(u + "/flaky/truncate?rate=1")
	if err == nil {
		_, err = io.ReadAll(resp.Body)
		resp.Body.Close()
	}
	if err == nil {
		t.Fatal("truncated body should surface as a read error")
	}
	_, body := do(t, http.DefaultClient, "GET", u+"/flaky/badjson?rate=1", "")
	var v any
	if json.Unmarshal([]byte(body), &v) == nil {
		t.Fatal("bad json should not parse")
	}
	_, body = do(t, http.DefaultClient, "GET", u+"/flaky/badjson?rate=0", "")
	if json.Unmarshal([]byte(body), &v) != nil {
		t.Fatal("good json should parse")
	}
}

func TestRateLimitTokenBucket(t *testing.T) {
	s := start(t, SuiteOptions{RateLimit: 20, RateBurst: 5}, Limited)
	u := s.URL(Limited)
	ok, limited := 0, 0
	var retry string
	for i := 0; i < 20; i++ {
		r, _ := do(t, http.DefaultClient, "GET", u+"/limited", "", "x-api-key", "k1")
		switch r.StatusCode {
		case 200:
			ok++
		case 429:
			limited++
			retry = r.Header.Get("retry-after")
		}
	}
	if ok < 5 || ok > 8 || limited < 12 || retry == "" {
		t.Fatalf("burst of 20: ok=%d limited=%d retry-after=%q", ok, limited, retry)
	}
	if r, _ := do(t, http.DefaultClient, "GET", u+"/limited", "", "x-api-key", "other"); r.StatusCode != 200 {
		t.Fatal("a different key has its own bucket")
	}
	time.Sleep(300 * time.Millisecond) // refills about 6 tokens
	if r, _ := do(t, http.DefaultClient, "GET", u+"/limited", "", "x-api-key", "k1"); r.StatusCode != 200 {
		t.Fatal("bucket should refill")
	}
	t.Logf("token bucket 20/s burst 5: %d ok, %d limited of 20 instant requests", ok, limited)
}

func TestRateLimitWindow(t *testing.T) {
	s := start(t, SuiteOptions{WindowLimit: 3, WindowLength: 300 * time.Millisecond}, Limited)
	u := s.URL(Limited)
	codes := []int{}
	for i := 0; i < 5; i++ {
		r, _ := do(t, http.DefaultClient, "GET", u+"/limited/window", "")
		codes = append(codes, r.StatusCode)
	}
	if !equal(codes, []int{200, 200, 200, 429, 429}) {
		t.Fatalf("window codes %v", codes)
	}
	time.Sleep(350 * time.Millisecond)
	if r, _ := do(t, http.DefaultClient, "GET", u+"/limited/window", ""); r.StatusCode != 200 {
		t.Fatal("new window should reset the count")
	}
}

func equal(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// ---- WebSocket: a raw RFC 6455 client written for the test ----

type rawWS struct {
	c  net.Conn
	br *bufio.Reader
}

func dialWS(t *testing.T, base, path string) *rawWS {
	t.Helper()
	addr := strings.TrimPrefix(base, "http://")
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	key := base64.StdEncoding.EncodeToString([]byte("0123456789abcdef"))
	req := "GET " + path + " HTTP/1.1\r\nHost: " + addr + "\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: " + key + "\r\n\r\n"
	c.Write([]byte(req))
	br := bufio.NewReader(c)
	resp, err := http.ReadResponse(br, nil)
	if err != nil || resp.StatusCode != 101 {
		t.Fatalf("handshake failed: %v %v", resp, err)
	}
	sum := sha1.Sum([]byte(key + wsGUID))
	if resp.Header.Get("Sec-WebSocket-Accept") != base64.StdEncoding.EncodeToString(sum[:]) {
		t.Fatal("wrong Sec-WebSocket-Accept")
	}
	t.Cleanup(func() { c.Close() })
	return &rawWS{c: c, br: br}
}

func (w *rawWS) send(op byte, fin bool, payload []byte) {
	b := byte(op)
	if fin {
		b |= 0x80
	}
	hdr := []byte{b}
	n := len(payload)
	switch {
	case n < 126:
		hdr = append(hdr, 0x80|byte(n))
	case n <= 0xFFFF:
		hdr = append(hdr, 0x80|126, byte(n>>8), byte(n))
	default:
		hdr = append(hdr, 0x80|127)
		hdr = binary.BigEndian.AppendUint64(hdr, uint64(n))
	}
	mask := []byte{1, 2, 3, 4}
	hdr = append(hdr, mask...)
	masked := make([]byte, n)
	for i := range payload {
		masked[i] = payload[i] ^ mask[i%4]
	}
	w.c.Write(append(hdr, masked...))
}

func (w *rawWS) recv(t *testing.T) (byte, []byte) {
	t.Helper()
	w.c.SetReadDeadline(time.Now().Add(3 * time.Second))
	var h [2]byte
	if _, err := io.ReadFull(w.br, h[:]); err != nil {
		t.Fatalf("read: %v", err)
	}
	n := int(h[1] & 0x7F)
	switch n {
	case 126:
		var b [2]byte
		io.ReadFull(w.br, b[:])
		n = int(binary.BigEndian.Uint16(b[:]))
	case 127:
		var b [8]byte
		io.ReadFull(w.br, b[:])
		n = int(binary.BigEndian.Uint64(b[:]))
	}
	p := make([]byte, n)
	io.ReadFull(w.br, p)
	return h[0] & 0x0F, p
}

func TestWebSocketEchoSizesPingFragments(t *testing.T) {
	s := start(t, SuiteOptions{}, WebSocket)
	w := dialWS(t, s.URL(WebSocket), "/ws")
	for _, size := range []int{0, 5, 125, 126, 300, 65535, 65536, 200000} {
		msg := bytes.Repeat([]byte("a"), size)
		w.send(opText, true, msg)
		op, got := w.recv(t)
		if op != opText || !bytes.Equal(got, msg) {
			t.Fatalf("echo of %d bytes failed (op %d, got %d bytes)", size, op, len(got))
		}
	}
	w.send(opBin, true, []byte{0, 1, 2})
	if op, got := w.recv(t); op != opBin || !bytes.Equal(got, []byte{0, 1, 2}) {
		t.Fatal("binary echo failed")
	}
	w.send(opPing, true, []byte("hi"))
	if op, got := w.recv(t); op != opPong || string(got) != "hi" {
		t.Fatalf("ping should get a pong with the same payload, got op %d %q", op, got)
	}
	w.send(opText, false, []byte("hel"))
	w.send(opCont, false, []byte("lo "))
	w.send(opCont, true, []byte("world"))
	if op, got := w.recv(t); op != opText || string(got) != "hello world" {
		t.Fatalf("fragments: op %d %q", op, got)
	}
	w.send(opClose, true, []byte{0x03, 0xE8})
	if op, _ := w.recv(t); op != opClose {
		t.Fatal("close should be echoed")
	}
}

func TestWebSocketRejectsBadClients(t *testing.T) {
	s := start(t, SuiteOptions{}, WebSocket)
	if r, _ := do(t, http.DefaultClient, "GET", s.URL(WebSocket)+"/ws", ""); r.StatusCode != 400 {
		t.Fatalf("plain GET should be 400, got %d", r.StatusCode)
	}
	// unmasked frame -> close 1002
	w := dialWS(t, s.URL(WebSocket), "/ws")
	w.c.Write([]byte{0x81, 0x01, 'x'})
	if op, p := w.recv(t); op != opClose || binary.BigEndian.Uint16(p) != 1002 {
		t.Fatalf("unmasked frame should close with 1002, got op %d %v", op, p)
	}
	// oversize -> close 1009
	w2 := dialWS(t, s.URL(WebSocket), "/ws")
	w2.send(opText, true, make([]byte, maxMessage+1))
	if op, p := w2.recv(t); op != opClose || binary.BigEndian.Uint16(p) != 1009 {
		t.Fatalf("oversize should close with 1009, got op %d %v", op, p)
	}
}

func TestWebSocketTicker(t *testing.T) {
	s := start(t, SuiteOptions{}, WebSocket)
	w := dialWS(t, s.URL(WebSocket), "/ws/ticker?ms=20")
	t0 := time.Now()
	for i := 1; i <= 5; i++ {
		_, p := w.recv(t)
		var m struct{ Seq int }
		json.Unmarshal(p, &m)
		if m.Seq != i {
			t.Fatalf("tick %d has seq %d", i, m.Seq)
		}
	}
	if d := time.Since(t0); d < 80*time.Millisecond || d > 400*time.Millisecond {
		t.Fatalf("5 ticks at 20ms took %v", d)
	}
	w.send(opText, true, []byte("stop"))
	for {
		op, _ := w.recv(t)
		if op == opClose {
			break
		}
	}
}

func TestCombinedAndStats(t *testing.T) {
	h := Combined(SuiteOptions{})
	srv := newTestServer(t, h)
	do(t, http.DefaultClient, "GET", srv+"/rest/items/1", "")
	do(t, http.DefaultClient, "GET", srv+"/rest/items/2", "")
	do(t, http.DefaultClient, "GET", srv+"/rest/items/nope", "")
	_, body := do(t, http.DefaultClient, "GET", srv+"/rest/__stats", "")
	var st struct {
		Requests int
		ByStatus map[string]int `json:"by_status"`
	}
	json.Unmarshal([]byte(body), &st)
	if st.Requests != 3 || st.ByStatus["200"] != 2 || st.ByStatus["400"] != 1 {
		t.Fatalf("stats wrong: %s", body)
	}
	if r, _ := do(t, http.DefaultClient, "GET", srv+"/nothing", ""); r.StatusCode != 404 {
		t.Fatal("unknown mount should be 404")
	}
}
