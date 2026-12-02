// Package httpx is the HTTP/1.1 and HTTP/2 transport.
package httpx

import (
	"compress/gzip"
	"context"
	"crypto/tls"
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

// Options configure the shared connection pool.
type Options struct {
	// ExtraSecrets are literals (such as client key material) scrubbed from every error message.
	ExtraSecrets       []string
	HTTP2              bool
	KeepAlive          bool
	InsecureSkipVerify bool
	MaxConnsPerHost    int
	MaxDials           int // concurrent dials; 0 means 32. Higher lowers start-up tail latency but can exhaust fds.
	Timeout            time.Duration
	// AllowHost is asked for the host of every request URL and redirect.
	// Return false to refuse. Nil allows only the base URL host.
	AllowHost func(host string) bool
	// Control is set on the dialer (use safety.DialControl) so every connection is
	// checked against the resolved IP, which also covers redirects and DNS tricks.
	Control func(network, address string, c syscall.RawConn) error
	// OnRefuse is called when a request or redirect is refused, so the caller can stop the run.
	OnRefuse func()
	// MaxBodyBytes bounds how much of a body is kept for extracts and checks.
	MaxBodyBytes int64

	// Set from the test file by FromTest.
	Auth           *spec.Auth
	NoRedirects    bool // true: a 3xx is returned as the response
	MaxRedirects   int  // 0 means 10
	Retries        int  // extra attempts after a connection error or 502/503/504
	AcceptEncoding string
	DiscardBody    bool
	Resolve        map[string]string // host or host:port -> IP; the dial control still checks the IP
	IPFamily       string            // 4 | 6 | any
	TLSConfig      *tls.Config       // from target.tls
}

// Transport implements proto.Transport for "http".
type Transport struct {
	opt     Options
	rt      *http.Transport
	refused atomic.Int64
	auth    *authState
}

// New builds the shared pool. Options that FromTest validated cannot fail
// here; invalid ones are ignored (auth is dropped), so call FromTest first.
func New(o Options) *Transport {
	if o.Timeout == 0 {
		o.Timeout = 30 * time.Second
	}
	if o.MaxBodyBytes == 0 {
		o.MaxBodyBytes = 1 << 20
	}
	if o.MaxRedirects == 0 {
		o.MaxRedirects = 10
	}
	tc := &tls.Config{MinVersion: tls.VersionTLS12}
	if o.TLSConfig != nil {
		tc = o.TLSConfig.Clone()
	}
	tc.InsecureSkipVerify = tc.InsecureSkipVerify || o.InsecureSkipVerify
	dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second, Control: o.Control}
	rt := &http.Transport{
		Proxy:               nil, // never pick a proxy from the environment: traffic goes where the test says
		DialContext:         limitedDial(familyDial(dialer.DialContext, o.IPFamily, o.Resolve), o.MaxDials),
		TLSClientConfig:     tc,
		ForceAttemptHTTP2:   o.HTTP2,
		DisableKeepAlives:   !o.KeepAlive,
		DisableCompression:  o.AcceptEncoding != "", // an explicit Accept-Encoding means we count and decode ourselves
		MaxIdleConnsPerHost: 1024,
		MaxConnsPerHost:     o.MaxConnsPerHost,
		IdleConnTimeout:     90 * time.Second,
		TLSHandshakeTimeout: 10 * time.Second,
	}
	if !o.HTTP2 {
		rt.TLSNextProto = map[string]func(string, *tls.Conn) http.RoundTripper{} // disables h2
	}
	a, _ := newAuth(o.Auth)
	return &Transport{opt: o, rt: rt, auth: a}
}

func (t *Transport) Name() string { return "http" }

func (t *Transport) client(s *proto.Session, base string) *http.Client {
	if c, ok := s.Conns["http"].(*http.Client); ok {
		return c
	}
	c := &http.Client{Transport: t.rt, Jar: s.Jar,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if t.opt.NoRedirects {
				return http.ErrUseLastResponse
			}
			if len(via) >= t.opt.MaxRedirects {
				return fmt.Errorf("stopped after %d redirects", t.opt.MaxRedirects)
			}
			if !t.allowed(req.URL.Host, base) {
				t.refused.Add(1)
				t.onRefuse()
				return errors.New("redirect to a host that is not allowed: " + req.URL.Hostname())
			}
			if req.URL.Host != via[0].URL.Host { // credentials never follow a redirect to another host
				req.Header.Del("Authorization")
				if t.auth != nil {
					req.Header.Del(t.auth.header)
				}
			}
			return nil
		}}
	s.Conns["http"] = c
	return c
}

func (t *Transport) onRefuse() {
	if t.opt.OnRefuse != nil {
		t.opt.OnRefuse()
	}
}

func (t *Transport) allowedHost(host string) bool {
	if t.opt.AllowHost != nil {
		return t.opt.AllowHost(host)
	}
	return false
}

func (t *Transport) allowed(host, base string) bool {
	if t.opt.AllowHost != nil {
		return t.opt.AllowHost(host)
	}
	u, err := url.Parse(base)
	return err == nil && strings.EqualFold(u.Host, host)
}

func fail(r proto.Response, kind metrics.ErrKind, msg string) proto.Response {
	r.Err, r.ErrMsg = kind, safety.RedactText(msg)
	if r.Start.IsZero() {
		r.Start = time.Now()
	}
	r.End = time.Now()
	return r
}

// failT is fail plus removal of the transport's known secrets.
func (t *Transport) failT(r proto.Response, kind metrics.ErrKind, msg string) proto.Response {
	return fail(r, kind, t.scrub(msg))
}

func idempotent(m string) bool {
	switch m {
	case http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodPut, http.MethodDelete, http.MethodTrace:
		return true
	}
	return false
}

func dialError(err error) bool {
	var oe *net.OpError
	return errors.As(err, &oe) && oe.Op == "dial"
}

// Do sends the (already interpolated) step.
func (t *Transport) Do(ctx context.Context, s *proto.Session, base string, step spec.Step) proto.Response {
	var r proto.Response
	h := step.HTTP
	if h == nil {
		return fail(r, metrics.ErrNetwork, "step has no http section")
	}
	target := h.Path
	if !strings.HasPrefix(target, "http://") && !strings.HasPrefix(target, "https://") {
		target = strings.TrimRight(base, "/") + "/" + strings.TrimLeft(target, "/")
	}
	u, err := url.Parse(target)
	if err != nil || !t.allowed(u.Host, base) {
		t.refused.Add(1)
		t.onRefuse()
		return fail(r, metrics.ErrNetwork, "request refused: host not allowed")
	}
	method := h.Method
	if method == "" {
		method = http.MethodGet
	}
	// Credentials go only to the base host, never to another allowed host.
	baseURL, _ := url.Parse(base)
	sendAuth := baseURL != nil && strings.EqualFold(baseURL.Host, u.Host)
	r.BytesOut = int64(len(h.Body))
	r.Start = time.Now()
	reauthed := false
	for attempt := 0; ; attempt++ {
		resp, used, err := t.once(ctx, s, base, method, target, h, sendAuth)
		retry := false
		switch {
		case err != nil:
			kind, msg := classify(err)
			if kind == metrics.ErrNetwork && attempt < t.opt.Retries && ctx.Err() == nil && (idempotent(method) || dialError(err)) {
				retry = true
			}
			if !retry {
				return t.failT(r, kind, msg)
			}
		case resp.StatusCode == 401 && used != "" && !reauthed:
			// The server rejected our cached token: fetch a new one and try once more.
			reauthed = true
			t.oauthToken(ctx, used) // result is picked up by the next once()
			drain(resp)
			attempt--
			continue
		case attempt < t.opt.Retries && idempotent(method) && (resp.StatusCode == 502 || resp.StatusCode == 503 || resp.StatusCode == 504):
			drain(resp)
			retry = true
		}
		if retry {
			wait := time.Duration(50<<uint(attempt)) * time.Millisecond
			if wait > time.Second {
				wait = time.Second
			}
			select {
			case <-time.After(wait):
			case <-ctx.Done():
				return t.failT(r, metrics.ErrTimeout, "canceled")
			}
			continue
		}
		return t.read(r, resp)
	}
}

func drain(resp *http.Response) {
	io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	resp.Body.Close()
}

// once sends one attempt. The response body is still open when it returns;
// its context is released when the body is closed.
func (t *Transport) once(ctx context.Context, s *proto.Session, base, method, target string, h *spec.HTTPStep, sendAuth bool) (*http.Response, string, error) {
	rctx, cancel := context.WithTimeout(ctx, t.opt.Timeout)
	req, err := http.NewRequestWithContext(rctx, method, target, strings.NewReader(h.Body))
	if err != nil {
		cancel()
		return nil, "", err
	}
	for k, v := range h.Headers {
		req.Header.Set(k, v)
	}
	if req.Header.Get("User-Agent") == "" {
		req.Header.Set("User-Agent", "classload")
	}
	if ae := t.opt.AcceptEncoding; ae != "" && ae != "none" && req.Header.Get("Accept-Encoding") == "" {
		req.Header.Set("Accept-Encoding", ae)
	}
	used := ""
	if sendAuth {
		if used, err = t.applyAuth(rctx, req); err != nil {
			cancel()
			return nil, "", err
		}
	}
	resp, err := t.client(s, base).Do(req)
	if err != nil {
		cancel()
		return nil, "", err
	}
	resp.Body = &cancelBody{resp.Body, cancel}
	return resp, used, nil
}

type cancelBody struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (c *cancelBody) Close() error { err := c.ReadCloser.Close(); c.cancel(); return err }

// read consumes the final response into r.
func (t *Transport) read(r proto.Response, resp *http.Response) proto.Response {
	defer resp.Body.Close()
	r.Status = resp.StatusCode
	r.Header = resp.Header
	var rd io.Reader = resp.Body
	cr := &countReader{r: rd}
	rd = cr
	var body []byte
	var rerr error
	if t.opt.DiscardBody {
		_, rerr = io.Copy(io.Discard, cr)
	} else {
		if t.opt.AcceptEncoding != "" && strings.EqualFold(resp.Header.Get("Content-Encoding"), "gzip") {
			// Only with an explicit Accept-Encoding: decode ourselves so BytesIn counts wire bytes.
			zr, err := gzip.NewReader(cr)
			if err != nil {
				rerr = err
			} else {
				body, rerr = io.ReadAll(io.LimitReader(zr, t.opt.MaxBodyBytes))
				zr.Close()
			}
			io.Copy(io.Discard, cr)
		} else {
			body, rerr = io.ReadAll(io.LimitReader(cr, t.opt.MaxBodyBytes))
			io.Copy(io.Discard, cr) // drain and count the rest so the connection is reused
		}
	}
	r.BytesIn = cr.n
	r.End = time.Now()
	r.Body = body
	if rerr != nil {
		r.Err, r.ErrMsg = classify(rerr)
		r.ErrMsg = t.scrub(r.ErrMsg)
	}
	return r
}

type countReader struct {
	r io.Reader
	n int64
}

func (c *countReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

func classify(err error) (metrics.ErrKind, string) {
	var ne net.Error
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout()) || errors.Is(err, os.ErrDeadlineExceeded) {
		return metrics.ErrTimeout, "no response within request_timeout (the target is slow or hung; raise target.request_timeout if that is expected)"
	}
	if errors.Is(err, syscall.EMFILE) || errors.Is(err, syscall.ENFILE) {
		return metrics.ErrFD, "too many open files (raise the ulimit or lower max_conns_per_host)"
	}
	if errors.Is(err, syscall.ECONNRESET) {
		return metrics.ErrReset, "connection reset by peer"
	}
	var oe *net.OpError
	if errors.As(err, &oe) && oe.Op == "dial" {
		return metrics.ErrDial, dialCause(err, oe)
	}
	return metrics.ErrNetwork, err.Error()
}

// dialCause names why a connection could not be made, in plain words:
// "connection refused to 127.0.0.1:1" instead of the raw Go error chain.
func dialCause(err error, oe *net.OpError) string {
	addr := ""
	if oe.Addr != nil {
		addr = oe.Addr.String()
	}
	var de *net.DNSError
	switch {
	case errors.As(err, &de):
		return "cannot resolve host " + de.Name + " (check the name in target.base_url)"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "connection refused to " + addr + " (nothing is listening there, or a firewall rejects it)"
	case errors.Is(err, syscall.EHOSTUNREACH), errors.Is(err, syscall.ENETUNREACH):
		return "no route to " + addr
	}
	return err.Error()
}

// Close drops a session's connection state.
func (t *Transport) Close(s *proto.Session) { delete(s.Conns, "http") }

// Shutdown closes the shared pool.
func (t *Transport) Shutdown() { t.rt.CloseIdleConnections() }

// Refused is how many requests or redirects were blocked by AllowHost.
func (t *Transport) Refused() int64 { return t.refused.Load() }

// limitedDial caps concurrent connection attempts. Without it an open workload
// whose first arrivals find no idle connection dials one connection per
// arrival, the dial cost slows responses, more arrivals pile up and the VU
// count spirals (measured: 3,000 VUs and 40% network errors at 8,000 req/s).
func limitedDial(d func(ctx context.Context, network, addr string) (net.Conn, error), n int) func(ctx context.Context, network, addr string) (net.Conn, error) {
	if n <= 0 {
		n = 32
	}
	sem := make(chan struct{}, n)
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		defer func() { <-sem }()
		return d(ctx, network, addr)
	}
}

// familyDial applies ip_family and resolve overrides before dialling. The
// dialer's Control still sees the final IP, so safety checks cannot be bypassed.
func familyDial(d func(ctx context.Context, network, addr string) (net.Conn, error), family string, resolve map[string]string) func(ctx context.Context, network, addr string) (net.Conn, error) {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		switch family {
		case "4":
			network = "tcp4"
		case "6":
			network = "tcp6"
		}
		if len(resolve) > 0 {
			if host, port, err := net.SplitHostPort(addr); err == nil {
				if ip, ok := resolve[strings.ToLower(host)+":"+port]; ok {
					addr = net.JoinHostPort(ip, port)
				} else if ip, ok := resolve[strings.ToLower(host)]; ok {
					addr = net.JoinHostPort(ip, port)
				}
			}
		}
		return d(ctx, network, addr)
	}
}
