package safety

import (
	"context"
	"fmt"
	"net"
	"strings"
	"sync"
	"syscall"
	"time"
)

// DialControl returns a function for net.Dialer.Control. It runs on the
// already resolved IP, so it also stops DNS tricks the name check cannot see:
// a third-party name that points at a blocked host's address, or a name that
// changes its answer between the check and the dial (rebinding). It refuses
// every IP that a blocked name (built in or from Options.Deny) currently
// resolves to. The answer is cached for five minutes.
func DialControl(o Options) func(network, address string, c syscall.RawConn) error {
	var (
		mu     sync.Mutex
		at     time.Time
		banned = map[string]string{}
	)
	names := append(append([]string{}, blocked...), o.Deny...)
	refresh := func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		m := map[string]string{}
		for _, n := range names {
			n = strings.TrimSpace(n)
			if n == "" {
				continue
			}
			ips, err := net.DefaultResolver.LookupIPAddr(ctx, n)
			if err != nil {
				continue
			}
			for _, ip := range ips {
				m[ip.IP.String()] = n
			}
		}
		banned, at = m, time.Now()
	}
	return func(network, address string, _ syscall.RawConn) error {
		host, _, err := net.SplitHostPort(address)
		if err != nil {
			return fmt.Errorf("safety: bad address %q", address)
		}
		mu.Lock()
		if time.Since(at) > 5*time.Minute {
			refresh()
		}
		n, hit := banned[net.ParseIP(host).String()]
		mu.Unlock()
		if hit {
			return fmt.Errorf("safety: %s resolves to the address of blocked host %s", address, n)
		}
		return nil
	}
}

// DialControlFor is DialControl plus one more rule for local runs: when the
// decision is local and no allowlist widens it, only loopback addresses may be
// dialled. A name such as "localhost" or "x.localhost" that a resolver or hosts
// file maps to a public address is then refused instead of trusted.
func DialControlFor(d Decision, o Options) func(network, address string, c syscall.RawConn) error {
	base := DialControl(o)
	return func(network, address string, c syscall.RawConn) error {
		if err := base(network, address, c); err != nil {
			return err
		}
		if d.Local && len(o.Allowlist) == 0 {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return fmt.Errorf("safety: bad address %q", address)
			}
			if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
				return fmt.Errorf("safety: local run refused to connect to non-loopback address %s", address)
			}
		}
		return nil
	}
}
