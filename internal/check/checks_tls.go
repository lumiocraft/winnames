package check

import (
	"context"
	"crypto/ecdsa"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"time"
)

type hsResult struct {
	State *tls.ConnectionState
	Err   error
}

func init() {
	impls["tls.version.legacy"] = tlsLegacy
	impls["tls.version.no13"] = tlsNo13
	impls["tls.cipher.weak"] = tlsCipher
	impls["tls.cert.expiry"] = certExpiry
	impls["tls.cert.untrusted"] = certUntrusted
	impls["tls.cert.weakkey"] = certWeakKey
	impls["tls.alpn.noh2"] = alpn
	impls["tls.redirect.http"] = redirectHTTP
}

// handshake is the TLS door. It goes through the same budget and gate as send.
// Verification is off during the probe (we want the certificate even when it
// is bad); the certificate checks verify it by hand.
func (r *run) handshake(ctx context.Context, key string, cfg *tls.Config) (*hsResult, error) {
	if h, ok := r.handshakes[key]; ok {
		return h, nil
	}
	if !r.hostAllowed(r.base.Host) {
		return nil, fmt.Errorf("%w: host", ErrRefused)
	}
	if err := r.spend(300); err != nil {
		r.lastErr = err
		return nil, err
	}
	port := r.base.Port()
	if port == "" {
		port = "443"
	}
	hctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	conn, err := r.dial(hctx, "tcp", net.JoinHostPort(r.base.Hostname(), port))
	if err != nil {
		h := &hsResult{Err: err}
		r.handshakes[key] = h
		return h, nil
	}
	defer conn.Close()
	cfg.ServerName = r.base.Hostname()
	cfg.InsecureSkipVerify = true //nolint: the certificate is verified by hand in certUntrusted
	c := tls.Client(conn, cfg)
	err = c.HandshakeContext(hctx)
	h := &hsResult{Err: err}
	if err == nil {
		st := c.ConnectionState()
		h.State = &st
	}
	r.handshakes[key] = h
	return h, nil
}

func (r *run) defaultHandshake(ctx context.Context) *hsResult {
	h, _ := r.handshake(ctx, "default", &tls.Config{MinVersion: tls.VersionTLS12, NextProtos: []string{"h2", "http/1.1"}})
	return h
}

func tlsLegacy(ctx context.Context, r *run, d Def) (*Finding, string) {
	var hits []string
	for _, v := range []uint16{tls.VersionTLS10, tls.VersionTLS11} {
		h, err := r.handshake(ctx, fmt.Sprintf("v%x", v), &tls.Config{MinVersion: v, MaxVersion: v})
		if err != nil {
			return nil, ""
		}
		if h.Err == nil {
			hits = append(hits, tls.VersionName(v)+" accepted")
		}
	}
	if len(hits) > 0 {
		return find(d, Certain, r.base.String(), strings.Join(hits, "; ")), ""
	}
	return nil, ""
}

func tlsNo13(ctx context.Context, r *run, d Def) (*Finding, string) {
	h, err := r.handshake(ctx, "tls13", &tls.Config{MinVersion: tls.VersionTLS13, MaxVersion: tls.VersionTLS13})
	if err != nil {
		return nil, ""
	}
	if h.State == nil && h.Err != nil && isNetErr(h.Err) {
		return nil, "could not connect"
	}
	if h.Err != nil {
		return find(d, Certain, r.base.String(), "TLS 1.3 handshake failed: "+short(h.Err.Error(), 120)), ""
	}
	return nil, ""
}

func isNetErr(err error) bool {
	var oe *net.OpError
	return errors.As(err, &oe) && oe.Op == "dial"
}

func tlsCipher(ctx context.Context, r *run, d Def) (*Finding, string) {
	groups := map[string][]uint16{}
	for _, s := range tls.InsecureCipherSuites() {
		n := s.Name
		switch {
		case strings.Contains(n, "RC4") || strings.Contains(n, "3DES"):
			groups["RC4/3DES"] = append(groups["RC4/3DES"], s.ID)
		default:
			groups["other insecure CBC/SHA-256 suites"] = append(groups["other insecure CBC/SHA-256 suites"], s.ID)
		}
	}
	for _, s := range tls.CipherSuites() {
		if strings.HasPrefix(s.Name, "TLS_RSA_WITH_") {
			groups["static RSA key exchange (no forward secrecy)"] = append(groups["static RSA key exchange (no forward secrecy)"], s.ID)
		}
	}
	var hits []string
	for _, name := range []string{"RC4/3DES", "other insecure CBC/SHA-256 suites", "static RSA key exchange (no forward secrecy)"} {
		ids := groups[name]
		if len(ids) == 0 {
			continue
		}
		h, err := r.handshake(ctx, "cs:"+name, &tls.Config{MinVersion: tls.VersionTLS10, MaxVersion: tls.VersionTLS12, CipherSuites: ids})
		if err != nil {
			return nil, ""
		}
		if h.Err == nil && h.State != nil {
			hits = append(hits, name+": "+tls.CipherSuiteName(h.State.CipherSuite)+" accepted")
		}
	}
	if len(hits) > 0 {
		return find(d, Certain, r.base.String(), strings.Join(hits, "; ")), ""
	}
	return nil, ""
}

func leaf(ctx context.Context, r *run) (*x509.Certificate, []*x509.Certificate, string) {
	h := r.defaultHandshake(ctx)
	if h == nil || h.State == nil || len(h.State.PeerCertificates) == 0 {
		return nil, nil, "no certificate (handshake failed)"
	}
	return h.State.PeerCertificates[0], h.State.PeerCertificates, ""
}

func certExpiry(ctx context.Context, r *run, d Def) (*Finding, string) {
	c, _, why := leaf(ctx, r)
	if c == nil {
		return nil, why
	}
	now := time.Now()
	switch {
	case now.After(c.NotAfter):
		return find(d, Certain, r.base.String(), "certificate expired on "+c.NotAfter.UTC().Format("2006-01-02")), ""
	case c.NotAfter.Sub(now) < 30*24*time.Hour:
		f := find(d, Certain, r.base.String(), fmt.Sprintf("certificate expires in %d days (%s)", int(c.NotAfter.Sub(now).Hours()/24), c.NotAfter.UTC().Format("2006-01-02")))
		f.Severity = Medium // the catalogue rates an expired certificate High, expiring soon Medium
		return f, ""
	}
	return nil, ""
}

func certUntrusted(ctx context.Context, r *run, d Def) (*Finding, string) {
	c, chain, why := leaf(ctx, r)
	if c == nil {
		return nil, why
	}
	inter := x509.NewCertPool()
	for _, x := range chain[1:] {
		inter.AddCert(x)
	}
	_, err := c.Verify(x509.VerifyOptions{DNSName: r.base.Hostname(), Roots: r.opts.RootCAs, Intermediates: inter})
	if err == nil {
		return nil, ""
	}
	var ci x509.CertificateInvalidError
	if errors.As(err, &ci) && ci.Reason == x509.Expired {
		return nil, "certificate expired (see tls.cert.expiry)"
	}
	return find(d, Certain, r.base.String(), "verification failed: "+short(err.Error(), 200)), ""
}

func certWeakKey(ctx context.Context, r *run, d Def) (*Finding, string) {
	c, _, why := leaf(ctx, r)
	if c == nil {
		return nil, why
	}
	var bad []string
	switch k := c.PublicKey.(type) {
	case *rsa.PublicKey:
		if k.N.BitLen() < 2048 {
			bad = append(bad, fmt.Sprintf("RSA key of %d bits", k.N.BitLen()))
		}
	case *ecdsa.PublicKey:
		if k.Curve.Params().BitSize < 256 {
			bad = append(bad, fmt.Sprintf("EC key of %d bits", k.Curve.Params().BitSize))
		}
	}
	switch c.SignatureAlgorithm {
	case x509.MD5WithRSA, x509.SHA1WithRSA, x509.ECDSAWithSHA1, x509.MD2WithRSA:
		bad = append(bad, "signature algorithm "+c.SignatureAlgorithm.String())
	}
	if len(bad) > 0 {
		return find(d, Certain, r.base.String(), strings.Join(bad, "; ")), ""
	}
	return nil, ""
}

func alpn(ctx context.Context, r *run, d Def) (*Finding, string) {
	h := r.defaultHandshake(ctx)
	if h == nil || h.State == nil {
		return nil, "handshake failed"
	}
	if h.State.NegotiatedProtocol != "h2" {
		return find(d, Certain, r.base.String(), "negotiated protocol: "+orNone(h.State.NegotiatedProtocol)), ""
	}
	return nil, ""
}

func orNone(s string) string {
	if s == "" {
		return "(none, HTTP/1.1)"
	}
	return s
}

func redirectHTTP(ctx context.Context, r *run, d Def) (*Finding, string) {
	target := r.opts.Inputs.HTTPURL
	if target == "" {
		u := *r.base
		u.Scheme = "http"
		u.Host = r.base.Hostname()
		target = u.String()
	}
	x := r.try(ctx, req{Method: "GET", URL: target})
	if x == nil {
		return nil, "request not sent"
	}
	if x.Err != nil {
		return nil, "plain-http address did not answer"
	}
	if x.Status >= 300 && x.Status < 400 {
		if lu, err := url.Parse(x.Header.Get("Location")); err == nil {
			if lu.Scheme == "https" {
				return nil, ""
			}
		}
	}
	return find(d, Certain, target, fmt.Sprintf("HTTP %d; %s", x.Status, hdrLine(x.Header, "Location"))), ""
}
