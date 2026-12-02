// Package wsx is the WebSocket transport (RFC 6455 client, standard library
// only). Steps: connect (once per virtual user), send (text or binary),
// expect (wait for the next message) and close.
//
// What a step records, because every step is one sample:
//
//	connect  time to open the socket and finish the handshake, status 101
//	send     time to write the message, status 200
//	expect   time from the last send (or from the start of the wait when
//	         nothing was sent since the last expect) to the message arriving,
//	         status 200. For an echo or request/reply socket this is the
//	         message round trip. The message is the response body, so the
//	         usual body checks and extracts work on it.
//	close    time for the close handshake, status 200
//
// Safety: every dial goes through Options.Control (safety.DialControlFor),
// the handshake host must pass Options.AllowHost, redirects are never
// followed, and errors are scrubbed of credentials.
package wsx

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/lumiocraft/classload/internal/metrics"
	"github.com/lumiocraft/classload/internal/proto"
	"github.com/lumiocraft/classload/internal/safety"
	"github.com/lumiocraft/classload/internal/spec"
)

const guid = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"

// Options configure the transport. Wire AllowHost, Control and OnRefuse the
// same way as for httpx.
type Options struct {
	AllowHost func(host string) bool // asked for the host of every handshake; nil allows only the base URL host
	Control   func(network, address string, c syscall.RawConn) error
	OnRefuse  func()

	TLSConfig          *tls.Config // from target.tls (httpx.FromTest builds it)
	InsecureSkipVerify bool
	IPFamily           string            // 4 | 6 | any
	Resolve            map[string]string // host or host:port -> IP; Control still checks the IP
	Timeout            time.Duration     // connect and default expect timeout; 0 means 10s
	MaxMessage         int64             // largest message accepted; 0 means 1 MiB

	// Authorize adds credentials to the handshake request (pass the httpx
	// transport's AuthorizeRequest so bearer, basic, api_key and OAuth2 work
	// the same on WebSocket steps). It is called only for the base host.
	Authorize func(ctx context.Context, req *http.Request) error
	// Secrets lists literals scrubbed from error messages.
	Secrets func() []string
}

// Transport implements proto.Transport for "ws".
type Transport struct {
	opt     Options
	refused atomic.Int64
}

// New builds the transport.
func New(o Options) *Transport {
	if o.Timeout == 0 {
		o.Timeout = 10 * time.Second
	}
	if o.MaxMessage == 0 {
		o.MaxMessage = 1 << 20
	}
	return &Transport{opt: o}
}

func (t *Transport) Name() string { return "ws" }

// Refused is how many handshakes were blocked by AllowHost.
func (t *Transport) Refused() int64 { return t.refused.Load() }

// state is what a session keeps for its socket.
type state struct {
	c        *conn
	lastSend time.Time // when the last send began; consumed by the next expect
}

func (t *Transport) onRefuse() {
	if t.opt.OnRefuse != nil {
		t.opt.OnRefuse()
	}
}

func (t *Transport) scrub(msg string) string {
	if t.opt.Secrets != nil {
		for _, s := range t.opt.Secrets() {
			if len(s) >= 4 {
				msg = strings.ReplaceAll(msg, s, safety.Redacted)
			}
		}
	}
	return safety.RedactText(msg)
}

func (t *Transport) fail(r proto.Response, kind metrics.ErrKind, msg string) proto.Response {
	r.Err, r.ErrMsg = kind, t.scrub(msg)
	if r.Start.IsZero() {
		r.Start = time.Now()
	}
	r.End = time.Now()
	return r
}

func (t *Transport) failErr(r proto.Response, err error) proto.Response {
	var ne net.Error
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, os.ErrDeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout()) {
		return t.fail(r, metrics.ErrTimeout, "timeout")
	}
	return t.fail(r, metrics.ErrNetwork, err.Error())
}

func (t *Transport) allowed(host, base string) bool {
	if t.opt.AllowHost != nil {
		return t.opt.AllowHost(host)
	}
	u, err := url.Parse(base)
	return err == nil && strings.EqualFold(u.Host, host)
}

// Do runs one WebSocket step.
func (t *Transport) Do(ctx context.Context, s *proto.Session, base string, step spec.Step) proto.Response {
	var r proto.Response
	w := step.WS
	if w == nil {
		return t.fail(r, metrics.ErrNetwork, "step has no ws section")
	}
	timeout := w.Timeout.D()
	if timeout <= 0 {
		timeout = t.opt.Timeout
	}
	st, _ := s.Conns["ws"].(*state)
	r.Start = time.Now()
	switch w.Action {
	case "connect":
		if st != nil {
			t.Close(s) // a second connect replaces the old socket
		}
		return t.connect(ctx, s, base, w, timeout, r)
	case "send":
		if st == nil || st.c.dead.Load() {
			return t.fail(r, metrics.ErrNetwork, "send without an open WebSocket (add a connect step first)")
		}
		payload, op, err := payloadOf(w)
		if err != nil {
			return t.fail(r, metrics.ErrNetwork, err.Error())
		}
		st.c.c.SetWriteDeadline(time.Now().Add(timeout))
		before := st.c.outBytes()
		if err := st.c.writeFrame(op, payload); err != nil {
			t.Close(s)
			return t.failErr(r, err)
		}
		r.End = time.Now()
		r.BytesOut = st.c.outBytes() - before
		r.Status = 200
		st.lastSend = r.Start
		return r
	case "expect":
		if st == nil {
			return t.fail(r, metrics.ErrNetwork, "expect without an open WebSocket (add a connect step first)")
		}
		if !st.lastSend.IsZero() {
			r.Start, st.lastSend = st.lastSend, time.Time{}
		}
		timer := time.NewTimer(timeout)
		defer timer.Stop()
		var m message
		var ok bool
		select {
		case m, ok = <-st.c.msgs:
		case <-timer.C:
			// The socket stays open and in sync: a later expect can still get the message.
			r.End = time.Now()
			return t.fail(r, metrics.ErrTimeout, "timeout")
		case <-ctx.Done():
			r.End = time.Now()
			return t.fail(r, metrics.ErrTimeout, "canceled")
		}
		if !ok { // the reader already reported the error to an earlier step
			return t.fail(r, metrics.ErrNetwork, "the WebSocket is closed")
		}
		// End is when the message arrived, not when this step got to read it,
		// so think time between send and expect does not count as latency.
		r.End = m.at
		if r.End.Before(r.Start) {
			r.End = r.Start
		}
		r.BytesIn = m.bytes
		if m.err != nil {
			t.Close(s)
			return t.failErr(r, m.err)
		}
		r.Status = 200
		r.Body = m.body
		r.Header = http.Header{"Opcode": {map[bool]string{true: "binary", false: "text"}[m.bin]}}
		if w.Message != "" && !strings.Contains(string(m.body), w.Message) {
			r.Err, r.ErrMsg = metrics.ErrCheck, "message does not contain the expected text"
		}
		return r
	case "close":
		if st == nil {
			r.Status, r.End = 200, time.Now() // nothing to close
			return r
		}
		before := st.c.outBytes()
		err := t.closeGraceful(st, timeout)
		r.BytesOut = st.c.outBytes() - before
		t.Close(s)
		r.End = time.Now()
		r.Status = 200
		if err != nil {
			return t.failErr(r, err)
		}
		return r
	}
	return t.fail(r, metrics.ErrNetwork, fmt.Sprintf("unknown ws action %q (use connect, send, expect or close)", w.Action))
}

func payloadOf(w *spec.WSStep) ([]byte, byte, error) {
	if w.Binary {
		b, err := base64.StdEncoding.DecodeString(w.Message)
		if err != nil {
			return nil, 0, errors.New("ws binary message must be base64")
		}
		return b, opBin, nil
	}
	return []byte(w.Message), opText, nil
}

// closeGraceful sends a close frame and waits for the reader to see the
// server's close (or the connection end).
func (t *Transport) closeGraceful(st *state, timeout time.Duration) error {
	if st.c.dead.Load() {
		return nil
	}
	st.c.c.SetWriteDeadline(time.Now().Add(timeout))
	if err := st.c.writeFrame(opClose, []byte{0x03, 0xE8}); err != nil { // 1000 normal
		return err
	}
	tm := time.NewTimer(timeout)
	defer tm.Stop()
	for {
		select {
		case _, ok := <-st.c.msgs: // drain until the reader ends
			if !ok {
				return nil
			}
		case <-tm.C:
			return context.DeadlineExceeded
		}
	}
}

// Close drops the session's socket.
func (t *Transport) Close(s *proto.Session) {
	if st, ok := s.Conns["ws"].(*state); ok {
		st.c.c.Close()
		go func() { // let the reader finish; never block the VU
			for range st.c.msgs {
			}
		}()
	}
	delete(s.Conns, "ws")
}

// Shutdown has nothing shared to release.
func (t *Transport) Shutdown() {}

func (t *Transport) connect(ctx context.Context, s *proto.Session, base string, w *spec.WSStep, timeout time.Duration, r proto.Response) proto.Response {
	target := w.Path
	switch {
	case strings.HasPrefix(target, "ws://"), strings.HasPrefix(target, "wss://"):
	case strings.HasPrefix(target, "http://"):
		target = "ws://" + target[len("http://"):]
	case strings.HasPrefix(target, "https://"):
		target = "wss://" + target[len("https://"):]
	default:
		b := strings.TrimRight(base, "/")
		switch {
		case strings.HasPrefix(b, "https://"):
			b = "wss://" + b[len("https://"):]
		case strings.HasPrefix(b, "http://"):
			b = "ws://" + b[len("http://"):]
		}
		target = b + "/" + strings.TrimLeft(target, "/")
	}
	u, err := url.Parse(target)
	if err != nil || u.Host == "" || !t.allowed(u.Host, base) {
		t.refused.Add(1)
		t.onRefuse()
		return t.fail(r, metrics.ErrNetwork, "websocket refused: host not allowed")
	}
	secure := u.Scheme == "wss"
	port := u.Port()
	if port == "" {
		port = map[bool]string{true: "443", false: "80"}[secure]
	}
	hctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	nc, err := t.dial(hctx, u.Hostname(), port)
	if err != nil {
		return t.failErr(r, err)
	}
	stop := context.AfterFunc(hctx, func() { nc.Close() })
	defer stop()
	if dl, ok := hctx.Deadline(); ok {
		nc.SetDeadline(dl)
	}
	if secure {
		cfg := &tls.Config{MinVersion: tls.VersionTLS12}
		if t.opt.TLSConfig != nil {
			cfg = t.opt.TLSConfig.Clone()
		}
		cfg.InsecureSkipVerify = cfg.InsecureSkipVerify || t.opt.InsecureSkipVerify
		if cfg.ServerName == "" {
			cfg.ServerName = u.Hostname()
		}
		cfg.NextProtos = []string{"http/1.1"} // the upgrade is an HTTP/1.1 feature
		tc := tls.Client(nc, cfg)
		if err := tc.HandshakeContext(hctx); err != nil {
			nc.Close()
			return t.failErr(r, err)
		}
		nc = tc
	}
	var key [16]byte
	rand.Read(key[:])
	k := base64.StdEncoding.EncodeToString(key[:])
	req, err := http.NewRequestWithContext(hctx, http.MethodGet, map[bool]string{true: "https", false: "http"}[secure]+"://"+u.Host+u.RequestURI(), nil)
	if err != nil {
		nc.Close()
		return t.fail(r, metrics.ErrNetwork, "bad websocket path")
	}
	req.Header.Set("Upgrade", "websocket")
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Sec-WebSocket-Key", k)
	req.Header.Set("Sec-WebSocket-Version", "13")
	req.Header.Set("User-Agent", "classload")
	if t.opt.Authorize != nil {
		if bu, e := url.Parse(base); e == nil && strings.EqualFold(bu.Host, u.Host) {
			if err := t.opt.Authorize(hctx, req); err != nil {
				nc.Close()
				return t.fail(r, metrics.ErrNetwork, err.Error())
			}
		}
	}
	c := &conn{c: nc, br: bufio.NewReader(nc), max: t.opt.MaxMessage}
	if err := req.Write(countWriter{nc, &c.out}); err != nil { // before the reader starts: no lock needed
		nc.Close()
		return t.failErr(r, err)
	}
	resp, err := http.ReadResponse(c.br, req)
	if err != nil {
		nc.Close()
		return t.failErr(r, err)
	}
	// ReadResponse consumed only the head; bytes of the head count as read.
	r.Header = resp.Header
	r.Status = resp.StatusCode
	if resp.StatusCode != http.StatusSwitchingProtocols {
		io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		resp.Body.Close()
		nc.Close()
		r.End = time.Now()
		if r.Status < 400 {
			r.Status = 502 // a 2xx/3xx is not an upgrade; never follow redirects
		}
		r.Err, r.ErrMsg = metrics.ErrStatus, fmt.Sprintf("websocket handshake answered %d instead of 101", resp.StatusCode)
		return r
	}
	sum := sha1.Sum([]byte(k + guid))
	if !strings.EqualFold(resp.Header.Get("Upgrade"), "websocket") || resp.Header.Get("Sec-WebSocket-Accept") != base64.StdEncoding.EncodeToString(sum[:]) {
		nc.Close()
		return t.fail(r, metrics.ErrNetwork, "websocket handshake: bad Upgrade or Sec-WebSocket-Accept from the server")
	}
	if ext := resp.Header.Get("Sec-WebSocket-Extensions"); ext != "" {
		nc.Close()
		return t.fail(r, metrics.ErrNetwork, "websocket handshake: server chose an extension nobody asked for")
	}
	nc.SetDeadline(time.Time{})
	hsOut, hsIn := c.out, c.in // read before the reader goroutine owns c.in
	c.startReader()
	s.Conns["ws"] = &state{c: c}
	r.End = time.Now()
	r.BytesOut, r.BytesIn = hsOut, hsIn
	return r
}

type countWriter struct {
	w io.Writer
	n *int64
}

func (c countWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	*c.n += int64(n)
	return n, err
}

func (t *Transport) dial(ctx context.Context, host, port string) (net.Conn, error) {
	network := "tcp"
	switch t.opt.IPFamily {
	case "4":
		network = "tcp4"
	case "6":
		network = "tcp6"
	}
	h := strings.ToLower(host)
	if ip, ok := t.opt.Resolve[h+":"+port]; ok {
		host = ip
	} else if ip, ok := t.opt.Resolve[h]; ok {
		host = ip
	}
	d := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second, Control: t.opt.Control}
	return d.DialContext(ctx, network, net.JoinHostPort(host, port))
}
