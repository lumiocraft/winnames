package check

import (
	"context"
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/lumiocraft/classload/internal/check/testsrv"
	"github.com/lumiocraft/classload/internal/safety"
	"github.com/lumiocraft/classload/internal/spec"
)

func opts(t *testing.T, base string, in Inputs) Options {
	t.Helper()
	test := &spec.Test{Name: "check", Target: spec.Target{BaseURL: base}}
	so := safety.Options{}
	d := safety.Check(test, so)
	if err := d.Err(); err != nil {
		t.Fatal(err)
	}
	return Options{Test: test, Decision: d, Safety: so, MaxLevel: L1, Inputs: in}
}

func fullInputs() Inputs {
	return Inputs{Paths: []string{"/", "/files/"}, APIPath: "/api", LoginURL: "/login", LoginForm: map[string]string{"user": "{user}", "pass": "{password}"},
		TestUser: "alice", RedirectURLs: []string{"/go"}}
}

func ids(fs []Finding) []string {
	var o []string
	for _, f := range fs {
		o = append(o, f.ID)
	}
	sort.Strings(o)
	return o
}

func runCheck(t *testing.T, o Options) *Result {
	t.Helper()
	res, err := Engine{}.Run(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func found(res *Result, id string) bool {
	for _, f := range res.Findings {
		if f.ID == id {
			return true
		}
	}
	return false
}

func TestVulnerableHTTPFindsEverything(t *testing.T) {
	s := httptest.NewServer(testsrv.Vulnerable())
	defer s.Close()
	res := runCheck(t, opts(t, s.URL, fullInputs()))
	want := []string{"hdr.csp.missing", "hdr.csp.unsafe", "hdr.nosniff.missing", "hdr.framing.missing", "hdr.referrer.missing", "hdr.permissions.missing",
		"hdr.banner.version", "hdr.cache.sensitive", "cookie.httponly.missing", "cookie.samesite.missing", "cookie.domain.broad",
		"cors.reflect.credentials", "cors.null.origin", "cors.origin.match.loose", "cors.preflight.open", "cors.vary.missing",
		"err.stacktrace", "err.sql.text", "exp.files.well-known", "exp.dirlist", "exp.trace.enabled", "exp.methods.options",
		"redir.open", "auth.ratelimit.none", "auth.lockout.none", "auth.enum.response", "res.headerlimit", "res.bodylimit"}
	for _, id := range want {
		if !found(res, id) {
			t.Errorf("missing finding %s; got %v; skipped %v", id, ids(res.Findings), res.Skipped)
		}
	}
	bound := DefaultSlack
	for _, d := range Catalog {
		if d.Level <= L1 {
			bound += d.Requests
		}
	}
	if res.Requests > bound {
		t.Errorf("sent %d requests, default budget is %d", res.Requests, bound)
	}
	for _, k := range res.Skipped {
		if k.Reason == "budget used up" {
			t.Errorf("%s skipped for budget under the default budget: catalogue bound too low", k.ID)
		}
	}
	for _, f := range res.Findings {
		if f.Fix == "" || f.Ref == "" || f.Evidence == "" {
			t.Errorf("%s: incomplete finding %+v", f.ID, f)
		}
		if strings.Contains(f.Evidence, "s3cr3t-value") || strings.Contains(f.Evidence, "hunter2") {
			t.Errorf("%s leaks a secret value: %s", f.ID, f.Evidence)
		}
	}
}

func TestCleanHTTPNoFindings(t *testing.T) {
	s := httptest.NewServer(testsrv.Clean())
	defer s.Close()
	in := fullInputs()
	in.Paths = []string{"/"}
	res := runCheck(t, opts(t, s.URL, in))
	if len(res.Findings) != 0 {
		for _, f := range res.Findings {
			t.Errorf("clean server flagged: %s %s", f.ID, f.Evidence)
		}
	}
	if len(res.Passed) < 20 {
		t.Errorf("only %d checks passed; skipped %v", len(res.Passed), res.Skipped)
	}
}

func startTLS(h http.Handler, cfg *tls.Config) *httptest.Server {
	s := httptest.NewUnstartedServer(h)
	s.TLS = cfg
	s.EnableHTTP2 = cfg != nil && len(cfg.NextProtos) > 0
	s.StartTLS()
	return s
}

func TestCleanTLS(t *testing.T) {
	ca := testsrv.NewCA()
	s := startTLS(testsrv.Clean(), testsrv.ModernTLS(ca.Leaf(testsrv.LeafOptions{})))
	defer s.Close()
	plain := httptest.NewServer(testsrv.PlainHTTP(s.URL, true))
	defer plain.Close()
	o := opts(t, s.URL, Inputs{HTTPURL: plain.URL})
	o.RootCAs = ca.Pool
	res := runCheck(t, o)
	if len(res.Findings) != 0 {
		for _, f := range res.Findings {
			t.Errorf("clean TLS flagged: %s %s", f.ID, f.Evidence)
		}
	}
	for _, id := range []string{"tls.version.legacy", "tls.version.no13", "tls.cipher.weak", "tls.cert.expiry", "tls.cert.untrusted", "tls.cert.weakkey", "tls.alpn.noh2", "tls.redirect.http", "hdr.hsts.missing", "hdr.hsts.weak"} {
		found := false
		for _, p := range res.Passed {
			found = found || p == id
		}
		if !found {
			t.Errorf("%s did not pass; skipped %v", id, res.Skipped)
		}
	}
}

func TestWeakTLS(t *testing.T) {
	ca := testsrv.NewCA()
	s := startTLS(testsrv.Vulnerable(), testsrv.WeakTLS(ca.Leaf(testsrv.LeafOptions{RSABits: 1024})))
	defer s.Close()
	plain := httptest.NewServer(testsrv.PlainHTTP(s.URL, false))
	defer plain.Close()
	o := opts(t, s.URL, Inputs{HTTPURL: plain.URL})
	o.RootCAs = ca.Pool
	res := runCheck(t, o)
	for _, id := range []string{"tls.version.legacy", "tls.version.no13", "tls.cipher.weak", "tls.cert.weakkey", "tls.alpn.noh2", "tls.redirect.http", "hdr.hsts.missing", "cookie.secure.missing"} {
		if !found(res, id) {
			t.Errorf("missing %s; got %v", id, ids(res.Findings))
		}
	}
	if found(res, "tls.cert.untrusted") {
		t.Error("trusted private CA reported as untrusted")
	}
}

func TestCertProblems(t *testing.T) {
	ca := testsrv.NewCA()
	// untrusted: do not pass the CA
	s := startTLS(testsrv.Clean(), testsrv.ModernTLS(ca.Leaf(testsrv.LeafOptions{})))
	res := runCheck(t, opts(t, s.URL, Inputs{}))
	s.Close()
	if !found(res, "tls.cert.untrusted") {
		t.Errorf("self-issued certificate not reported: %v", ids(res.Findings))
	}
	// expiring in 5 days
	s = startTLS(testsrv.Clean(), testsrv.ModernTLS(ca.Leaf(testsrv.LeafOptions{NotAfter: time.Now().Add(5 * 24 * time.Hour)})))
	o := opts(t, s.URL, Inputs{})
	o.RootCAs = ca.Pool
	res = runCheck(t, o)
	s.Close()
	if !found(res, "tls.cert.expiry") || found(res, "tls.cert.untrusted") {
		t.Errorf("expiry: %v", ids(res.Findings))
	}
	// already expired
	s = startTLS(testsrv.Clean(), testsrv.ModernTLS(ca.Leaf(testsrv.LeafOptions{NotAfter: time.Now().Add(-time.Hour)})))
	o = opts(t, s.URL, Inputs{})
	o.RootCAs = ca.Pool
	res = runCheck(t, o)
	s.Close()
	if !found(res, "tls.cert.expiry") {
		t.Errorf("expired: %v", ids(res.Findings))
	}
}
