package mock

import (
	"crypto/tls"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
)

func tlsClient(t *testing.T, m *TLSMaterial, clientCert bool, h2 bool) *http.Client {
	t.Helper()
	cfg, err := m.ClientConfig(clientCert)
	if err != nil {
		t.Fatal(err)
	}
	tr := &http.Transport{TLSClientConfig: cfg, ForceAttemptHTTP2: h2, MaxIdleConnsPerHost: 100}
	if !h2 {
		tr.TLSNextProto = map[string]func(string, *tls.Conn) http.RoundTripper{}
	}
	t.Cleanup(tr.CloseIdleConnections)
	return &http.Client{Transport: tr}
}

func startTLS(t *testing.T, to TLSOptions) *TLSServer {
	t.Helper()
	s, err := StartTLS("127.0.0.1:0", Options{}, to, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

func info(t *testing.T, c *http.Client, u string) map[string]any {
	t.Helper()
	resp, err := c.Get(u + "/tls/info")
	if err != nil {
		t.Fatalf("GET /tls/info: %v", err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("bad json %q", b)
	}
	m["_major"] = float64(resp.ProtoMajor)
	return m
}

func TestTLSNegotiatesHTTP2(t *testing.T) {
	s := startTLS(t, TLSOptions{})
	m := info(t, tlsClient(t, s.Material, false, true), s.URL)
	if m["_major"] != 2.0 || m["alpn"] != "h2" || m["proto"] != "HTTP/2.0" {
		t.Fatalf("expected h2, got %v", m)
	}
	t.Logf("negotiated %v, %v, %v", m["proto"], m["tls_version"], m["cipher"])
}

func TestTLSHTTP1Only(t *testing.T) {
	s := startTLS(t, TLSOptions{HTTP1Only: true})
	// a client that asks for h2 still gets HTTP/1.1
	m := info(t, tlsClient(t, s.Material, false, true), s.URL)
	if m["_major"] != 1.0 || m["alpn"] != "http/1.1" {
		t.Fatalf("expected http/1.1, got %v", m)
	}
}

func TestTLSUntrustedClientFails(t *testing.T) {
	s := startTLS(t, TLSOptions{})
	other, _ := NewTLSMaterial() // a different CA
	c := tlsClient(t, other, false, true)
	if _, err := c.Get(s.URL + "/"); err == nil || !strings.Contains(err.Error(), "certificate") {
		t.Fatalf("a client that does not trust the CA must fail the handshake, got %v", err)
	}
	// and the right CA works, mock routes answer over TLS
	good := tlsClient(t, s.Material, false, true)
	resp, err := good.Get(s.URL + "/status/204")
	if err != nil || resp.StatusCode != 204 {
		t.Fatalf("status over TLS: %v %v", resp, err)
	}
}

func TestHTTP2MultiplexesOverFewConnections(t *testing.T) {
	s := startTLS(t, TLSOptions{})
	c := tlsClient(t, s.Material, false, true)
	info(t, c, s.URL) // warm up: Go dials extra connections for requests that race the first handshake
	var wg sync.WaitGroup
	for i := 0; i < 60; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, err := c.Get(s.URL + "/m/slow/slow?ms=100")
			if err == nil {
				io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
			}
		}()
	}
	wg.Wait()
	n := s.Accepted()
	t.Logf("60 concurrent h2 requests used %d TCP connection(s)", n)
	if n > 4 {
		t.Fatalf("h2 should multiplex, but %d connections were opened", n)
	}
	// the same load over HTTP/1.1 needs many
	s1 := startTLS(t, TLSOptions{HTTP1Only: true})
	c1 := tlsClient(t, s1.Material, false, false)
	for i := 0; i < 60; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, err := c1.Get(s1.URL + "/m/slow/slow?ms=100")
			if err == nil {
				io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
			}
		}()
	}
	wg.Wait()
	if s1.Accepted() < 20 {
		t.Fatalf("h1 should need many connections, got %d", s1.Accepted())
	}
	t.Logf("same 60 requests over HTTP/1.1 used %d connections", s1.Accepted())
}

func TestMTLSRequired(t *testing.T) {
	s := startTLS(t, TLSOptions{ClientAuth: ClientAuthRequired})
	if _, err := tlsClient(t, s.Material, false, true).Get(s.URL + "/tls/info"); err == nil {
		t.Fatal("mTLS: a client without a certificate must be refused")
	}
	m := info(t, tlsClient(t, s.Material, true, true), s.URL)
	if m["client_cn"] != "classload-client" {
		t.Fatalf("mTLS: server should see the client certificate, got %v", m)
	}
	// a certificate from another CA is refused
	other, _ := NewTLSMaterial()
	cfg, _ := other.ClientConfig(true)
	cfg.RootCAs = s.Material.caPool // trust the server, present the wrong client cert
	tr := &http.Transport{TLSClientConfig: cfg, ForceAttemptHTTP2: true}
	defer tr.CloseIdleConnections()
	if _, err := (&http.Client{Transport: tr}).Get(s.URL + "/tls/info"); err == nil {
		t.Fatal("mTLS: a certificate from another CA must be refused")
	}
}

func TestMTLSOptional(t *testing.T) {
	s := startTLS(t, TLSOptions{ClientAuth: ClientAuthOptional})
	if m := info(t, tlsClient(t, s.Material, false, true), s.URL); m["client_cn"] != nil {
		t.Fatalf("no cert sent, none expected: %v", m)
	}
	if m := info(t, tlsClient(t, s.Material, true, true), s.URL); m["client_cn"] != "classload-client" {
		t.Fatalf("cert sent should be seen: %v", m)
	}
}

func TestTLSRefusesNonLoopback(t *testing.T) {
	for _, a := range []string{"0.0.0.0:0", "192.168.1.9:0", "example.com:0"} {
		if s, err := StartTLS(a, Options{}, TLSOptions{}, nil); err == nil {
			s.Close()
			t.Fatalf("StartTLS(%q) should be refused", a)
		}
	}
}

func TestTLSMaterialIsFreshAndInMemory(t *testing.T) {
	a, _ := NewTLSMaterial()
	b, _ := NewTLSMaterial()
	if string(a.CAPEM) == string(b.CAPEM) || string(a.ClientKeyPEM) == string(b.ClientKeyPEM) {
		t.Fatal("every start must generate new keys")
	}
}
