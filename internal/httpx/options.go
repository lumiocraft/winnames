package httpx

import (
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"

	"github.com/lumiocraft/classload/internal/spec"
)

// FromTest copies the target and auth settings of a test into Options. The
// caller still sets AllowHost, Control and OnRefuse (the safety wiring), and
// may override fields afterwards. Relative file paths are read from t.BaseDir.
func FromTest(t *spec.Test) (Options, error) {
	tg := t.Target
	o := Options{
		HTTP2: tg.HTTP2, KeepAlive: tg.KeepAlive == nil || *tg.KeepAlive, InsecureSkipVerify: tg.InsecureSkipVerify,
		MaxConnsPerHost: tg.MaxConnsPerHost, MaxDials: tg.MaxDials, Timeout: tg.RequestTimeout.D(),
		NoRedirects: tg.FollowRedirects != nil && !*tg.FollowRedirects, MaxRedirects: tg.MaxRedirects,
		Retries: tg.Retries, AcceptEncoding: tg.AcceptEncoding, DiscardBody: tg.DiscardBody,
		Resolve: tg.Resolve, IPFamily: tg.IPFamily, Auth: t.Auth,
	}
	if o.Retries < 0 || o.Retries > 10 {
		return o, fmt.Errorf("target.retries must be 0 to 10, got %d (each retry is extra traffic on the target)", o.Retries)
	}
	if o.MaxRedirects < 0 || o.MaxRedirects > 50 {
		return o, fmt.Errorf("target.max_redirects must be 0 to 50, got %d", o.MaxRedirects)
	}
	if tg.TLS != nil {
		c, err := tlsConfig(tg.TLS, t.BaseDir)
		if err != nil {
			return o, err
		}
		o.TLSConfig = c
		o.ExtraSecrets = keyMaterial(tg.TLS, t.BaseDir)
	}
	if err := checkOptions(o); err != nil {
		return o, err
	}
	if o.DiscardBody {
		for _, sc := range append(append([]spec.Scenario{}, t.Scenarios...), spec.Scenario{Steps: append(append([]spec.Step{}, t.Setup...), t.Teardown...)}) {
			for _, st := range sc.Steps {
				for _, e := range st.Extract {
					if strings.HasPrefix(e.From, "body") {
						return o, fmt.Errorf("target.discard_body is on but step %q extracts from the body", st.Name)
					}
				}
				for _, c := range st.Checks {
					if strings.HasPrefix(c.Kind, "body_") || c.Kind == "json_eq" {
						return o, fmt.Errorf("target.discard_body is on but step %q checks the body", st.Name)
					}
				}
			}
		}
	}
	if _, err := newAuth(o.Auth); err != nil {
		return o, err
	}
	return o, nil
}

func checkOptions(o Options) error {
	switch o.IPFamily {
	case "", "any", "4", "6":
	default:
		return fmt.Errorf("target.ip_family must be 4, 6 or any, got %q", o.IPFamily)
	}
	for k, v := range o.Resolve {
		if k == "" || strings.ContainsAny(k, "/ ") {
			return fmt.Errorf("target.resolve: bad host %q (use host or host:port)", k)
		}
		if net.ParseIP(v) == nil {
			return fmt.Errorf("target.resolve: %q must map to an IP address, got %q", k, v)
		}
	}
	return nil
}

func rel(base, p string) string {
	if p == "" || filepath.IsAbs(p) || base == "" {
		return p
	}
	return filepath.Join(base, p)
}

// tlsConfig builds the client TLS settings. Key material is read once here;
// errors name the file but never print its contents.
func tlsConfig(c *spec.TLS, baseDir string) (*tls.Config, error) {
	cfg := &tls.Config{MinVersion: tls.VersionTLS12, ServerName: c.ServerName}
	switch c.MinVersion {
	case "", "1.2":
	case "1.3":
		cfg.MinVersion = tls.VersionTLS13
	default:
		return nil, fmt.Errorf("target.tls.min_version must be 1.2 or 1.3, got %q", c.MinVersion)
	}
	if c.CAFile != "" {
		pem, err := os.ReadFile(rel(baseDir, c.CAFile))
		if err != nil {
			return nil, fmt.Errorf("target.tls.ca_file: cannot read %s", c.CAFile)
		}
		pool, err := x509.SystemCertPool()
		if err != nil || pool == nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("target.tls.ca_file: %s holds no PEM certificate", c.CAFile)
		}
		cfg.RootCAs = pool
	}
	if (c.CertFile == "") != (c.KeyFile == "") {
		return nil, fmt.Errorf("target.tls: cert_file and key_file go together")
	}
	if c.CertFile != "" {
		crt, err := os.ReadFile(rel(baseDir, c.CertFile))
		if err != nil {
			return nil, fmt.Errorf("target.tls.cert_file: cannot read %s", c.CertFile)
		}
		key, err := os.ReadFile(rel(baseDir, c.KeyFile))
		if err != nil {
			return nil, fmt.Errorf("target.tls.key_file: cannot read %s", c.KeyFile)
		}
		pair, err := tls.X509KeyPair(crt, key)
		if err != nil {
			// The library error can quote parsing details; keep it generic.
			return nil, fmt.Errorf("target.tls: cert_file and key_file are not a valid matching pair")
		}
		cfg.Certificates = []tls.Certificate{pair}
	}
	return cfg, nil
}

// keyMaterial returns the private key text and its base64 body lines, so an
// error message that quotes the key is scrubbed.
func keyMaterial(c *spec.TLS, baseDir string) []string {
	if c == nil || c.KeyFile == "" {
		return nil
	}
	b, err := os.ReadFile(rel(baseDir, c.KeyFile))
	if err != nil {
		return nil
	}
	out := []string{strings.TrimSpace(string(b))}
	for _, ln := range strings.Split(string(b), "\n") {
		if ln = strings.TrimSpace(ln); len(ln) >= 16 && !strings.HasPrefix(ln, "-----") {
			out = append(out, ln)
		}
	}
	return out
}
