package e2e

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/lumiocraft/classload/internal/graphqlx"
	"github.com/lumiocraft/classload/internal/grpcx"
	"github.com/lumiocraft/classload/internal/httpx"
	"github.com/lumiocraft/classload/internal/metrics"
	"github.com/lumiocraft/classload/internal/proto"
	"github.com/lumiocraft/classload/internal/spec"
)

// buildTransports returns the transports for a run, keyed by protocol name.
// The default is the small stdlib reference below, so the plan can run before
// internal/httpx and internal/wsx exist. When they land, point this variable
// at their constructors (one line) and the same plan then tests them too.
var buildTransports = func(t spec.Target, tlsCfg *tls.Config) map[string]proto.Transport {
	var h proto.Transport
	if tlsCfg != nil {
		// a test that needs its own certificates (mTLS) uses the reference client:
		// httpx has no client certificate or CA option yet
		h = newRefHTTP(t, tlsCfg)
	} else {
		keep := t.KeepAlive == nil || *t.KeepAlive
		h = httpx.New(httpx.Options{HTTP2: t.HTTP2, KeepAlive: keep, InsecureSkipVerify: t.InsecureSkipVerify,
			MaxConnsPerHost: t.MaxConnsPerHost, Timeout: t.RequestTimeout.D()})
	}
	ho := httpx.Options{HTTP2: t.HTTP2, InsecureSkipVerify: t.InsecureSkipVerify, Timeout: t.RequestTimeout.D()}
	return map[string]proto.Transport{"http": h, "ws": &refWS{},
		"graphql": graphqlx.New(ho),
		"grpc":    grpcx.New(grpcx.Options{InsecureSkipVerify: t.InsecureSkipVerify, Timeout: t.RequestTimeout.D()})}
}

// ---- http ------------------------------------------------------------------

type refHTTP struct {
	c  *http.Client
	tr *http.Transport
}

func newRefHTTP(t spec.Target, tlsCfg *tls.Config) *refHTTP {
	if tlsCfg == nil {
		tlsCfg = &tls.Config{MinVersion: tls.VersionTLS12}
	}
	tr := &http.Transport{
		TLSClientConfig:     tlsCfg,
		ForceAttemptHTTP2:   t.HTTP2,
		MaxIdleConnsPerHost: 512,
		DisableKeepAlives:   t.KeepAlive != nil && !*t.KeepAlive,
	}
	if !t.HTTP2 {
		// a non-nil empty map turns h2 off, so Target.HTTP2=false means HTTP/1.1
		tr.TLSNextProto = map[string]func(string, *tls.Conn) http.RoundTripper{}
	}
	return &refHTTP{tr: tr, c: &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

func (h *refHTTP) Name() string { return "http" }

func (h *refHTTP) Do(ctx context.Context, s *proto.Session, base string, st spec.Step) proto.Response {
	var r proto.Response
	if st.HTTP == nil {
		r.Err, r.ErrMsg = metrics.ErrNetwork, "no http step"
		return r
	}
	m := st.HTTP.Method
	if m == "" {
		m = "GET"
	}
	req, err := http.NewRequestWithContext(ctx, m, strings.TrimRight(base, "/")+st.HTTP.Path, strings.NewReader(st.HTTP.Body))
	if err != nil {
		r.Err, r.ErrMsg = metrics.ErrNetwork, err.Error()
		return r
	}
	for k, v := range st.HTTP.Headers {
		req.Header.Set(k, v)
	}
	r.BytesOut = int64(len(st.HTTP.Body))
	r.Start = time.Now()
	resp, err := h.c.Do(req)
	if err != nil {
		r.End = time.Now()
		r.Err, r.ErrMsg = classify(err), err.Error()
		return r
	}
	b, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	r.End = time.Now()
	r.Status, r.Header, r.Body, r.BytesIn = resp.StatusCode, resp.Header, b, int64(len(b))
	if err != nil {
		r.Err, r.ErrMsg = classify(err), err.Error()
	}
	return r
}

func classify(err error) metrics.ErrKind {
	var ne net.Error
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout()) {
		return metrics.ErrTimeout
	}
	return metrics.ErrNetwork
}

func (h *refHTTP) Close(*proto.Session) {}
func (h *refHTTP) Shutdown()            { h.tr.CloseIdleConnections() }

// ---- websocket (text frames only, enough for echo) ---------------------------

type refWS struct{}

type wsClient struct {
	c net.Conn
	r *bufio.Reader
}

func (*refWS) Name() string { return "ws" }

func (w *refWS) Do(ctx context.Context, s *proto.Session, base string, st spec.Step) proto.Response {
	var r proto.Response
	fail := func(err error) proto.Response {
		r.End = time.Now()
		r.Err, r.ErrMsg = classify(err), err.Error()
		return r
	}
	if st.WS == nil {
		return fail(errors.New("no ws step"))
	}
	r.Start = time.Now()
	cl, _ := s.Conns["ws"].(*wsClient)
	switch st.WS.Action {
	case "connect":
		u, err := url.Parse(base)
		if err != nil {
			return fail(err)
		}
		var d net.Dialer
		c, err := d.DialContext(ctx, "tcp", u.Host)
		if err != nil {
			return fail(err)
		}
		key := make([]byte, 16)
		rand.Read(key)
		fmt.Fprintf(c, "GET %s HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\n\r\n",
			st.WS.Path, u.Host, b64(key))
		br := bufio.NewReader(c)
		resp, err := http.ReadResponse(br, nil)
		if err != nil {
			c.Close()
			return fail(err)
		}
		if resp.StatusCode != 101 {
			c.Close()
			r.Status = resp.StatusCode
			return fail(fmt.Errorf("upgrade refused: %d", resp.StatusCode))
		}
		s.Conns["ws"] = &wsClient{c: c, r: br}
		r.Status = 101
	case "send":
		if cl == nil {
			return fail(errors.New("ws not connected"))
		}
		if err := cl.write(0x1, []byte(st.WS.Message)); err != nil {
			return fail(err)
		}
		r.BytesOut = int64(len(st.WS.Message))
		r.Status = 200
	case "expect":
		if cl == nil {
			return fail(errors.New("ws not connected"))
		}
		to := st.WS.Timeout.D()
		if to <= 0 {
			to = 5 * time.Second
		}
		cl.c.SetReadDeadline(time.Now().Add(to))
		msg, err := cl.read()
		if err != nil {
			return fail(err)
		}
		r.Body, r.BytesIn, r.Status = msg, int64(len(msg)), 200
	case "close":
		if cl != nil {
			cl.write(0x8, binary.BigEndian.AppendUint16(nil, 1000))
			cl.c.Close()
			delete(s.Conns, "ws")
		}
		r.Status = 200
	default:
		return fail(errors.New("unknown ws action " + st.WS.Action))
	}
	r.End = time.Now()
	return r
}

func (w *refWS) Close(s *proto.Session) {
	if cl, _ := s.Conns["ws"].(*wsClient); cl != nil {
		cl.c.Close()
		delete(s.Conns, "ws")
	}
}
func (*refWS) Shutdown() {}

func b64(b []byte) string { return base64.StdEncoding.EncodeToString(b) }

func (c *wsClient) write(op byte, p []byte) error {
	var hdr bytes.Buffer
	hdr.WriteByte(0x80 | op)
	switch {
	case len(p) < 126:
		hdr.WriteByte(0x80 | byte(len(p)))
	case len(p) < 65536:
		hdr.WriteByte(0x80 | 126)
		hdr.Write(binary.BigEndian.AppendUint16(nil, uint16(len(p))))
	default:
		hdr.WriteByte(0x80 | 127)
		hdr.Write(binary.BigEndian.AppendUint64(nil, uint64(len(p))))
	}
	mask := make([]byte, 4)
	rand.Read(mask)
	hdr.Write(mask)
	body := make([]byte, len(p))
	for i := range p {
		body[i] = p[i] ^ mask[i%4]
	}
	hdr.Write(body)
	_, err := c.c.Write(hdr.Bytes())
	return err
}

func (c *wsClient) read() ([]byte, error) {
	for {
		var h [2]byte
		if _, err := io.ReadFull(c.r, h[:]); err != nil {
			return nil, err
		}
		op, n := h[0]&0x0f, int(h[1]&0x7f)
		switch n {
		case 126:
			var x [2]byte
			if _, err := io.ReadFull(c.r, x[:]); err != nil {
				return nil, err
			}
			n = int(binary.BigEndian.Uint16(x[:]))
		case 127:
			var x [8]byte
			if _, err := io.ReadFull(c.r, x[:]); err != nil {
				return nil, err
			}
			n = int(binary.BigEndian.Uint64(x[:]))
		}
		p := make([]byte, n)
		if _, err := io.ReadFull(c.r, p); err != nil {
			return nil, err
		}
		switch op {
		case 0x1, 0x2:
			return p, nil
		case 0x8:
			return nil, io.EOF
		}
	}
}
