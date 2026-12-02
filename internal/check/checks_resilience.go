package check

import (
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"time"
)

// L2 resilience checks. They hold slow connections and open many connections
// to the target, which is why the level needs --resilience and the typed
// --resilience-confirm (see normalise). Everything still goes through the
// same gate: the pinned, DialControl-checked dialer, the single budget (one
// request per connection, matching the catalogue bounds) and the run
// deadline. Connections hold only a fixed harmless request head or body;
// nothing is ever read back beyond one byte per connection.

func init() {
	impls["res.slowheaders"] = resSlowHeaders
	impls["res.slowbody"] = resSlowBody
	impls["res.connlimit"] = resConnLimit
	// res.overload.degrade (load ramp) is not in this build; it is reported
	// as "not implemented" like any check without a runner.
}

// rawConn opens one bare connection to the pinned target address. The host
// rule, the DNS pin and the dial-time IP check are the same as for probes.
func (r *run) rawConn(ctx context.Context) (net.Conn, error) {
	port := r.base.Port()
	if port == "" {
		if r.base.Scheme == "https" {
			port = "443"
		} else {
			port = "80"
		}
	}
	c, err := r.dial(ctx, "tcp", net.JoinHostPort(r.host, port))
	if err != nil {
		return nil, err
	}
	if r.base.Scheme == "https" {
		t := tls.Client(c, r.tlsCfg())
		if err := t.HandshakeContext(ctx); err != nil {
			c.Close()
			return nil, err
		}
		return t, nil
	}
	return c, nil
}

// holdSlow trickles one harmless byte per connection per step until the hold
// time ends, then counts how many connections the server never closed and
// never answered: those read nothing before a short deadline. It closes every
// connection.
func holdSlow(ctx context.Context, conns []net.Conn, hold time.Duration) (open int) {
	step := hold / 8
	if step < 100*time.Millisecond {
		step = 100 * time.Millisecond
	}
	for end := time.Now().Add(hold); time.Now().Before(end); {
		if ctx.Err() != nil {
			break
		}
		time.Sleep(step)
		for _, c := range conns {
			c.SetWriteDeadline(time.Now().Add(2 * time.Second))
			_, _ = io.WriteString(c, "a") // server may have closed it; that is the point
		}
	}
	buf := make([]byte, 1)
	for _, c := range conns {
		c.SetReadDeadline(time.Now().Add(400 * time.Millisecond))
		if _, err := c.Read(buf); err != nil {
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				open++ // no answer, no close: the server is still holding it
			}
		}
		c.Close()
	}
	return open
}

// slowOutcome turns the held-connection count into a finding. A target that
// kept most slow connections open for the whole hold gets the finding; the
// availability probe afterwards keeps a busy-but-fine server from looking
// broken.
func (r *run) slowOutcome(ctx context.Context, d Def, open, total int, hold time.Duration) (*Finding, string) {
	if total == 0 {
		return nil, "could not open a connection"
	}
	ev := fmt.Sprintf("%d of %d connections with an unfinished request were still open after %s", open, total, hold.Round(time.Millisecond))
	if open*2 <= total {
		return nil, "" // the server closed or answered most of them
	}
	conf := Likely
	after := r.try(ctx, req{Method: "GET", URL: r.base.String()})
	if after == nil || after.Err != nil {
		conf = Certain
		ev += "; a normal request afterwards failed"
	}
	return find(d, conf, r.base.String(), ev), ""
}

// resSlowHeaders holds connections with the request head unfinished
// (slowloris style). Pass: the server closes them within its header timeout.
func resSlowHeaders(ctx context.Context, r *run, d Def) (*Finding, string) {
	cfg := r.opts.Resilient
	var conns []net.Conn
	for i := 0; i < cfg.SlowConns; i++ {
		if err := r.spend(200); err != nil {
			r.lastErr = err
			break
		}
		c, err := r.rawConn(ctx)
		if err != nil {
			break
		}
		c.SetWriteDeadline(time.Now().Add(2 * time.Second))
		fmt.Fprintf(c, "GET / HTTP/1.1\r\nHost: %s\r\nUser-Agent: classload-check/0.1\r\nX-Classload-Slow: ", r.host)
		conns = append(conns, c)
	}
	return r.slowOutcome(ctx, d, holdSlow(ctx, conns, cfg.SlowHold), len(conns), cfg.SlowHold)
}

// resSlowBody holds connections with an announced request body that arrives
// one byte at a time. Pass: the server times the body read out.
func resSlowBody(ctx context.Context, r *run, d Def) (*Finding, string) {
	cfg := r.opts.Resilient
	bodyLen := int(cfg.SlowHold/(time.Second/2)) + 16 // announced; only a few bytes are ever sent
	var conns []net.Conn
	for i := 0; i < cfg.SlowConns; i++ {
		if err := r.spend(256); err != nil {
			r.lastErr = err
			break
		}
		c, err := r.rawConn(ctx)
		if err != nil {
			break
		}
		c.SetWriteDeadline(time.Now().Add(2 * time.Second))
		fmt.Fprintf(c, "POST %s HTTP/1.1\r\nHost: %s\r\nUser-Agent: classload-check/0.1\r\nContent-Type: application/octet-stream\r\nContent-Length: %d\r\n\r\n",
			r.opts.Inputs.APIPath, r.host, bodyLen)
		conns = append(conns, c)
	}
	return r.slowOutcome(ctx, d, holdSlow(ctx, conns, cfg.SlowHold), len(conns), cfg.SlowHold)
}

// resConnLimit opens many connections at once and completes a plain GET on
// each. A server with a per-client connection limit refuses or 503s some of
// them; one without answers all.
func resConnLimit(ctx context.Context, r *run, d Def) (*Finding, string) {
	n := r.opts.Resilient.SlowConns
	var conns []net.Conn
	for i := 0; i < n; i++ {
		if err := r.spend(300); err != nil {
			r.lastErr = err
			break
		}
		c, err := r.rawConn(ctx)
		if err != nil {
			break
		}
		conns = append(conns, c)
	}
	if len(conns) < 10 {
		for _, c := range conns {
			c.Close()
		}
		return nil, fmt.Sprintf("only %d connections opened; too few to tell", len(conns))
	}
	answered, limited := 0, 0
	buf := make([]byte, 32)
	for _, c := range conns {
		c.SetDeadline(time.Now().Add(5 * time.Second))
		fmt.Fprintf(c, "GET / HTTP/1.1\r\nHost: %s\r\nUser-Agent: classload-check/0.1\r\nConnection: close\r\n\r\n", r.host)
		nr, err := c.Read(buf)
		c.Close()
		if err != nil || nr == 0 {
			limited++ // refused or reset: some limit acted
			continue
		}
		answered++
	}
	if limited == 0 {
		return find(d, Likely, r.base.String(),
			fmt.Sprintf("all %d simultaneous connections from one client were answered; no per-client connection limit seen", answered)), ""
	}
	return nil, ""
}
