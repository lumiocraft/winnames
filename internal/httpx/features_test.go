package httpx

import (
	"compress/gzip"
	"context"
	"encoding/json"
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

	"github.com/lumiocraft/classload/internal/metrics"
	"github.com/lumiocraft/classload/internal/mock"
	"github.com/lumiocraft/classload/internal/spec"
)

func local(h string) bool {
	return strings.HasPrefix(h, "127.0.0.1") || strings.HasPrefix(h, "example.test")
}

func get(tr *Transport, base, path string) (r struct {
	Status int
	Body   string
	Err    metrics.ErrKind
	Msg    string
	In     int64
}) {
	x := tr.Do(context.Background(), sess(), base, spec.Step{HTTP: &spec.HTTPStep{Path: path}})
	r.Status, r.Body, r.Err, r.Msg, r.In = x.Status, string(x.Body), x.Err, x.ErrMsg, x.BytesIn
	return
}

func hdrServer(t *testing.T) (*httptest.Server, *sync.Map) {
	seen := &sync.Map{}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, k := range []string{"Authorization", "X-Api-Key", "X-Token"} {
			if v := r.Header.Get(k); v != "" {
				seen.Store(k, v)
			}
		}
		fmt.Fprint(w, "ok")
	}))
	t.Cleanup(s.Close)
	return s, seen
}

func newT(t *testing.T, tst *spec.Test) *Transport {
	t.Helper()
	o, err := FromTest(tst)
	if err != nil {
		t.Fatal(err)
	}
	o.AllowHost = local
	return New(o)
}

func TestStaticAuth(t *testing.T) {
	srv, seen := hdrServer(t)
	cases := []struct {
		a      spec.Auth
		hdr, v string
	}{
		{spec.Auth{Kind: "bearer", Token: "tok-123456"}, "Authorization", "Bearer tok-123456"},
		{spec.Auth{Kind: "basic", User: "ann", Password: "pw-98765"}, "Authorization", "Basic YW5uOnB3LTk4NzY1"},
		{spec.Auth{Kind: "api_key", Token: "key-abcdef"}, "X-Api-Key", "key-abcdef"},
		{spec.Auth{Kind: "api_key", Token: "key-abcdef", Header: "X-Token"}, "X-Token", "key-abcdef"},
	}
	for _, c := range cases {
		a := c.a
		seen.Range(func(k, _ any) bool { seen.Delete(k); return true })
		tr := newT(t, &spec.Test{Auth: &a})
		if r := get(tr, srv.URL, "/"); r.Status != 200 {
			t.Fatal(r)
		}
		if v, _ := seen.Load(c.hdr); v != c.v {
			t.Errorf("%s: header %s = %v, want %s", a.Kind, c.hdr, v, c.v)
		}
	}
}

func TestAuthOnlyForBaseHost(t *testing.T) {
	a, _ := hdrServer(t)
	b, seenB := hdrServer(t)
	tr := newT(t, &spec.Test{Auth: &spec.Auth{Kind: "bearer", Token: "tok-123456"}})
	get(tr, a.URL, b.URL+"/") // absolute URL to another allowed host
	if _, ok := seenB.Load("Authorization"); ok {
		t.Fatal("credentials leaked to a second host")
	}
}

func TestStepHeaderWinsOverAuth(t *testing.T) {
	srv, seen := hdrServer(t)
	tr := newT(t, &spec.Test{Auth: &spec.Auth{Kind: "bearer", Token: "tok-123456"}})
	tr.Do(context.Background(), sess(), srv.URL, spec.Step{HTTP: &spec.HTTPStep{Path: "/", Headers: map[string]string{"Authorization": "Bearer mine"}}})
	if v, _ := seen.Load("Authorization"); v != "Bearer mine" {
		t.Fatal(v)
	}
}

func oauthServer(t *testing.T, life int, fetches *atomic.Int64, status int) *httptest.Server {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := fetches.Add(1)
		u, p, _ := r.BasicAuth()
		if status != 200 {
			http.Error(w, "bad client "+u+" secret "+p, status)
			return
		}
		r.ParseForm()
		if r.Form.Get("grant_type") != "client_credentials" || u != "cid" || p != "s3cret-value" || r.Form.Get("scope") != "read" {
			http.Error(w, "bad request", 400)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"access_token": fmt.Sprintf("at-%d", n), "expires_in": life, "token_type": "bearer"})
	}))
	t.Cleanup(s.Close)
	return s
}

func oauthTest(tokenURL string) *spec.Test {
	return &spec.Test{Auth: &spec.Auth{Kind: "oauth2_client_credentials", TokenURL: tokenURL, ClientID: "cid", Secret: "s3cret-value", Scope: "read"}}
}

func TestOAuthCachedAndShared(t *testing.T) {
	var fetches atomic.Int64
	ts := oauthServer(t, 3600, &fetches, 200)
	var gotTokens sync.Map
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotTokens.Store(r.Header.Get("Authorization"), true)
		fmt.Fprint(w, "ok")
	}))
	defer api.Close()
	tr := newT(t, oauthTest(ts.URL+"/token"))
	var wg sync.WaitGroup
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if r := get(tr, api.URL, "/"); r.Status != 200 {
				t.Error(r)
			}
		}()
	}
	wg.Wait()
	if fetches.Load() != 1 {
		t.Fatalf("token fetched %d times for 40 requests, want 1", fetches.Load())
	}
	if _, ok := gotTokens.Load("Bearer at-1"); !ok {
		t.Fatal("api never saw the token")
	}
}

func TestOAuthRefreshesBeforeExpiry(t *testing.T) {
	var fetches atomic.Int64
	ts := oauthServer(t, 2, &fetches, 200) // 2s life, refreshed at 1.8s
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "ok") }))
	defer api.Close()
	tr := newT(t, oauthTest(ts.URL))
	get(tr, api.URL, "/")
	get(tr, api.URL, "/")
	if fetches.Load() != 1 {
		t.Fatal("early refetch")
	}
	time.Sleep(1900 * time.Millisecond)
	get(tr, api.URL, "/")
	if fetches.Load() != 2 {
		t.Fatalf("fetches=%d after expiry, want 2", fetches.Load())
	}
}

func TestOAuthRetriesOn401WithNewToken(t *testing.T) {
	var fetches atomic.Int64
	ts := oauthServer(t, 3600, &fetches, 200)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer at-1" { // server revoked the first token
			w.WriteHeader(401)
			return
		}
		fmt.Fprint(w, "ok")
	}))
	defer api.Close()
	tr := newT(t, oauthTest(ts.URL))
	if r := get(tr, api.URL, "/"); r.Status != 200 || fetches.Load() != 2 {
		t.Fatalf("%+v fetches=%d", r, fetches.Load())
	}
}

func TestOAuthFailureLeaksNothing(t *testing.T) {
	var fetches atomic.Int64
	ts := oauthServer(t, 3600, &fetches, 401)
	tr := newT(t, oauthTest(ts.URL))
	r := get(tr, "http://127.0.0.1:1", "/")
	if r.Err == metrics.ErrNone {
		t.Fatal("must fail")
	}
	for _, s := range []string{"s3cret-value", "cid", "bad client"} {
		if strings.Contains(r.Msg, s) {
			t.Fatalf("error message leaks %q: %s", s, r.Msg)
		}
	}
}

func TestOAuthTokenURLMustBeAllowed(t *testing.T) {
	tr := newT(t, oauthTest("http://token.elsewhere.example/token"))
	var refused atomic.Int64
	tr.opt.OnRefuse = func() { refused.Add(1) }
	r := get(tr, "http://127.0.0.1:1", "/")
	if r.Err == metrics.ErrNone || tr.Refused() != 1 {
		t.Fatalf("%+v refused=%d", r, tr.Refused())
	}
}

func TestSecretsScrubbedFromNetworkErrors(t *testing.T) {
	tr := newT(t, &spec.Test{Auth: &spec.Auth{Kind: "bearer", Token: "tok-123456"}})
	if got := tr.scrub("dial failed for tok-123456 here"); strings.Contains(got, "tok-123456") {
		t.Fatal(got)
	}
	a := spec.Auth{Kind: "basic", User: "u", Password: "hunter22", Token: "tt-1234"}
	if s := fmt.Sprintf("%v %+v %#v", a, a, a); strings.Contains(s, "hunter22") || strings.Contains(s, "tt-1234") {
		t.Fatal("Auth prints secrets:", s)
	}
}

func TestEnvExpansion(t *testing.T) {
	t.Setenv("CL_TEST_TOKEN", "from-env-1234")
	srv, seen := hdrServer(t)
	tr := newT(t, &spec.Test{Auth: &spec.Auth{Kind: "bearer", Token: "${CL_TEST_TOKEN}"}})
	get(tr, srv.URL, "/")
	if v, _ := seen.Load("Authorization"); v != "Bearer from-env-1234" {
		t.Fatal(v)
	}
	if _, err := FromTest(&spec.Test{Auth: &spec.Auth{Kind: "bearer", Token: "${CL_TEST_NOT_SET_XYZ}"}}); err == nil || !strings.Contains(err.Error(), "CL_TEST_NOT_SET_XYZ") {
		t.Fatal("unset variable must be an error:", err)
	}
}

func redirectServer(t *testing.T, hops int, finalURL string) *httptest.Server {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var n int
		fmt.Sscanf(r.URL.Path, "/r/%d", &n)
		switch {
		case r.URL.Path == "/x":
			http.Redirect(w, r, finalURL, 302)
		case n < hops:
			http.Redirect(w, r, fmt.Sprintf("/r/%d", n+1), 302)
		default:
			fmt.Fprint(w, "arrived")
		}
	}))
	t.Cleanup(s.Close)
	return s
}

func TestRedirectSettings(t *testing.T) {
	srv := redirectServer(t, 5, "")
	f := false
	if r := get(newT(t, &spec.Test{Target: spec.Target{FollowRedirects: &f}}), srv.URL, "/r/0"); r.Status != 302 || r.Err != metrics.ErrNone {
		t.Fatalf("follow_redirects=false: %+v", r)
	}
	if r := get(newT(t, &spec.Test{}), srv.URL, "/r/0"); r.Status != 200 || r.Body != "arrived" {
		t.Fatalf("default follows: %+v", r)
	}
	if r := get(newT(t, &spec.Test{Target: spec.Target{MaxRedirects: 3}}), srv.URL, "/r/0"); r.Err == metrics.ErrNone || !strings.Contains(r.Msg, "3 redirects") {
		t.Fatalf("max_redirects=3 on a 5-hop chain: %+v", r)
	}
	if r := get(newT(t, &spec.Test{Target: spec.Target{MaxRedirects: 6}}), srv.URL, "/r/0"); r.Status != 200 {
		t.Fatalf("max_redirects=6: %+v", r)
	}
}

func TestCredentialsDoNotFollowRedirectToOtherHost(t *testing.T) {
	other, seen := hdrServer(t)
	srv := redirectServer(t, 0, other.URL+"/")
	tr := newT(t, &spec.Test{Auth: &spec.Auth{Kind: "api_key", Token: "key-abcdef"}})
	if r := get(tr, srv.URL, "/x"); r.Status != 200 {
		t.Fatal(r)
	}
	if _, ok := seen.Load("X-Api-Key"); ok {
		t.Fatal("api key followed the redirect to a different host")
	}
}

func TestRetries(t *testing.T) {
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) <= 2 {
			w.WriteHeader(503)
			return
		}
		fmt.Fprint(w, "ok")
	}))
	defer srv.Close()
	tr := newT(t, &spec.Test{Target: spec.Target{Retries: 2}})
	if r := get(tr, srv.URL, "/"); r.Status != 200 || hits.Load() != 3 {
		t.Fatalf("%+v hits=%d", r, hits.Load())
	}
	hits.Store(0)
	tr = newT(t, &spec.Test{Target: spec.Target{Retries: 1}})
	if r := get(tr, srv.URL, "/"); r.Status != 503 || hits.Load() != 2 {
		t.Fatalf("retries=1 must stop after 2 attempts: %+v hits=%d", r, hits.Load())
	}
	// POST is not replayed on a 503
	hits.Store(0)
	tr = newT(t, &spec.Test{Target: spec.Target{Retries: 3}})
	r := tr.Do(context.Background(), sess(), srv.URL, spec.Step{HTTP: &spec.HTTPStep{Method: "POST", Path: "/", Body: "x"}})
	if r.Status != 503 || hits.Load() != 1 {
		t.Fatalf("POST retried: %d hits", hits.Load())
	}
	// no retries by default
	hits.Store(0)
	if r := get(newT(t, &spec.Test{}), srv.URL, "/"); r.Status != 503 || hits.Load() != 1 {
		t.Fatal("default must not retry")
	}
}

func TestRetryAfterConnectionDrop(t *testing.T) {
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) == 1 {
			c, _, _ := w.(http.Hijacker).Hijack()
			c.Close()
			return
		}
		fmt.Fprint(w, "ok")
	}))
	defer srv.Close()
	tr := newT(t, &spec.Test{Target: spec.Target{Retries: 1}})
	if r := get(tr, srv.URL, "/"); r.Status != 200 || hits.Load() != 2 {
		t.Fatalf("%+v hits=%d", r, hits.Load())
	}
}

func TestAcceptEncodingAndDiscardBody(t *testing.T) {
	payload := strings.Repeat("classload ", 5000)
	var ae atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ae.Store(r.Header.Get("Accept-Encoding"))
		if strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
			w.Header().Set("Content-Encoding", "gzip")
			zw := gzip.NewWriter(w)
			zw.Write([]byte(payload))
			zw.Close()
			return
		}
		fmt.Fprint(w, payload)
	}))
	defer srv.Close()

	r := get(newT(t, &spec.Test{Target: spec.Target{AcceptEncoding: "gzip"}}), srv.URL, "/")
	if r.Body != payload || r.In >= int64(len(payload))/5 || ae.Load() != "gzip" {
		t.Fatalf("gzip: body ok=%v wire=%d payload=%d ae=%v", r.Body == payload, r.In, len(payload), ae.Load())
	}
	r = get(newT(t, &spec.Test{Target: spec.Target{AcceptEncoding: "identity"}}), srv.URL, "/")
	if r.Body != payload || r.In != int64(len(payload)) || ae.Load() != "identity" {
		t.Fatalf("identity: %d %v", r.In, ae.Load())
	}
	// discard_body: nothing kept, bytes still counted
	x := newT(t, &spec.Test{Target: spec.Target{DiscardBody: true, AcceptEncoding: "identity"}}).Do(context.Background(), sess(), srv.URL, spec.Step{HTTP: &spec.HTTPStep{Path: "/"}})
	if x.Body != nil || x.BytesIn != int64(len(payload)) || x.Status != 200 {
		t.Fatalf("discard: body=%d in=%d", len(x.Body), x.BytesIn)
	}
	// discard_body with a body extract is refused up front
	_, err := FromTest(&spec.Test{Target: spec.Target{DiscardBody: true}, Scenarios: []spec.Scenario{{Steps: []spec.Step{{Name: "s", Extract: []spec.Extract{{Var: "v", From: "body_json", Expr: "a"}}}}}}})
	if err == nil {
		t.Fatal("discard_body + body extract must be an error")
	}
}

func TestResolveAndIPFamily(t *testing.T) {
	srv, _ := hdrServer(t)
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(srv.URL, "http://"))
	var dialed atomic.Value
	o, err := FromTest(&spec.Test{Target: spec.Target{Resolve: map[string]string{"example.test": "127.0.0.1"}}})
	if err != nil {
		t.Fatal(err)
	}
	o.AllowHost = local
	o.Control = func(network, address string, _ syscall.RawConn) error { dialed.Store(address); return nil }
	if r := get(New(o), "http://example.test:"+port, "/"); r.Status != 200 || dialed.Load() != "127.0.0.1:"+port {
		t.Fatalf("%+v dialed=%v", r, dialed.Load())
	}
	// the dial control sees the resolved IP, so a refusing control still wins
	o.Control = func(network, address string, _ syscall.RawConn) error { return fmt.Errorf("refused %s", address) }
	if r := get(New(o), "http://example.test:"+port, "/"); r.Err == metrics.ErrNone {
		t.Fatal("dial control bypassed by resolve")
	}
	// ip_family 6 cannot reach an IPv4-only listener; 4 can
	if r := get(newT(t, &spec.Test{Target: spec.Target{IPFamily: "6"}}), srv.URL, "/"); r.Err == metrics.ErrNone {
		t.Fatal("ip_family 6 reached an IPv4 listener")
	}
	if r := get(newT(t, &spec.Test{Target: spec.Target{IPFamily: "4"}}), srv.URL, "/"); r.Status != 200 {
		t.Fatalf("%+v", r)
	}
	for _, bad := range []spec.Target{{IPFamily: "5"}, {Resolve: map[string]string{"h": "not-an-ip"}}, {Retries: 11}} {
		if _, err := FromTest(&spec.Test{Target: bad}); err == nil {
			t.Errorf("%+v must be rejected", bad)
		}
	}
}

func writePEM(t *testing.T, name string, b []byte) string {
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestTLSSettings(t *testing.T) {
	s, err := mock.StartTLS("127.0.0.1:0", mock.Options{}, mock.TLSOptions{ClientAuth: mock.ClientAuthRequired}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	m := s.Material
	ca := writePEM(t, "ca.pem", m.CAPEM)
	crt := writePEM(t, "c.pem", m.ClientCertPEM)
	key := writePEM(t, "k.pem", m.ClientKeyPEM)
	h2 := func(tl *spec.TLS) *Transport {
		o, err := FromTest(&spec.Test{Target: spec.Target{HTTP2: true, TLS: tl}})
		if err != nil {
			t.Fatal(err)
		}
		o.AllowHost = local
		return New(o)
	}
	full := &spec.TLS{CAFile: ca, CertFile: crt, KeyFile: key}
	r := get(h2(full), s.URL, "/tls/info")
	if r.Status != 200 || !strings.Contains(r.Body, "classload-client") || !strings.Contains(r.Body, `"alpn":"h2"`) {
		t.Fatalf("mTLS: %+v", r)
	}
	// min_version 1.3
	r = get(h2(&spec.TLS{CAFile: ca, CertFile: crt, KeyFile: key, MinVersion: "1.3"}), s.URL, "/tls/info")
	if r.Status != 200 || !strings.Contains(r.Body, "TLS 1.3") {
		t.Fatalf("1.3: %+v", r)
	}
	// no client cert: server refuses the handshake
	if r := get(h2(&spec.TLS{CAFile: ca}), s.URL, "/tls/info"); r.Err == metrics.ErrNone {
		t.Fatal("mTLS server accepted a client without a certificate")
	}
	// no CA: the server's private CA is not trusted
	if r := get(h2(&spec.TLS{CertFile: crt, KeyFile: key}), s.URL, "/tls/info"); r.Err == metrics.ErrNone {
		t.Fatal("untrusted CA accepted")
	}
	// wrong server_name fails verification
	if r := get(h2(&spec.TLS{CAFile: ca, CertFile: crt, KeyFile: key, ServerName: "wrong.example"}), s.URL, "/tls/info"); r.Err == metrics.ErrNone {
		t.Fatal("wrong server_name accepted")
	}
	// a correct server_name (a SAN of the mock cert) works
	if r := get(h2(&spec.TLS{CAFile: ca, CertFile: crt, KeyFile: key, ServerName: "localhost"}), s.URL, "/tls/info"); r.Status != 200 {
		t.Fatalf("server_name localhost: %+v", r)
	}
}

func TestTLSConfigErrorsNeverQuoteKeys(t *testing.T) {
	m, err := mock.NewTLSMaterial()
	if err != nil {
		t.Fatal(err)
	}
	crt := writePEM(t, "c.pem", m.ClientCertPEM)
	other, _ := mock.NewTLSMaterial()
	badKey := writePEM(t, "k.pem", other.ClientKeyPEM) // does not match crt
	_, err = FromTest(&spec.Test{Target: spec.Target{TLS: &spec.TLS{CertFile: crt, KeyFile: badKey}}})
	if err == nil {
		t.Fatal("mismatched pair accepted")
	}
	body := strings.SplitN(string(other.ClientKeyPEM), "\n", 3)[1]
	if strings.Contains(err.Error(), body) || strings.Contains(err.Error(), "PRIVATE KEY") {
		t.Fatal("error quotes key material:", err)
	}
	for _, bad := range []spec.TLS{{MinVersion: "1.1"}, {CertFile: crt}, {CAFile: "/nonexistent/ca.pem"}, {CAFile: crt + ".nope"}} {
		b := bad
		if _, err := FromTest(&spec.Test{Target: spec.Target{TLS: &b}}); err == nil {
			t.Errorf("%+v must be rejected", bad)
		}
	}
	// a file that is not a certificate
	junk := writePEM(t, "junk.pem", []byte("not a cert"))
	if _, err := FromTest(&spec.Test{Target: spec.Target{TLS: &spec.TLS{CAFile: junk}}}); err == nil {
		t.Fatal("junk CA accepted")
	}
}

func TestRelativeTLSPathsUseBaseDir(t *testing.T) {
	m, _ := mock.NewTLSMaterial()
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "ca.pem"), m.CAPEM, 0o600)
	if _, err := FromTest(&spec.Test{BaseDir: dir, Target: spec.Target{TLS: &spec.TLS{CAFile: "ca.pem"}}}); err != nil {
		t.Fatal(err)
	}
}

func TestCredentialsStrippedOnSameServerOtherHostname(t *testing.T) {
	other, seen := hdrServer(t)
	// same listener port, different host name: the case Go's default policy keeps for subdomains
	alt := strings.Replace(other.URL, "127.0.0.1", "localhost", 1)
	srv := redirectServer(t, 0, alt+"/")
	o, err := FromTest(&spec.Test{Auth: &spec.Auth{Kind: "bearer", Token: "tok-abcdef"}})
	if err != nil {
		t.Fatal(err)
	}
	o.AllowHost = func(h string) bool { return local(h) || strings.HasPrefix(h, "localhost") }
	tr := New(o)
	if r := get(tr, srv.URL, "/x"); r.Status != 200 {
		t.Fatal(r)
	}
	if _, ok := seen.Load("Authorization"); ok {
		t.Fatal("Authorization followed a redirect to another host name")
	}
}

func TestKeyMaterialIsScrubbed(t *testing.T) {
	tr := New(Options{ExtraSecrets: []string{"MIIEvQIBADANBgkqhkiG9w0B"}})
	got := tr.scrub("handshake failed near MIIEvQIBADANBgkqhkiG9w0B end")
	if strings.Contains(got, "MIIEvQ") {
		t.Fatal(got)
	}
	if s := tr.Secrets(); len(s) == 0 {
		t.Fatal("Secrets must include the extra secrets")
	}
}
