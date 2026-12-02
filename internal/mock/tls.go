package mock

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"sync/atomic"
	"time"
)

// ClientAuth says what the TLS mock asks of the client certificate.
type ClientAuth int

const (
	ClientAuthNone     ClientAuth = iota // no client certificate wanted
	ClientAuthOptional                   // verified when sent, not required
	ClientAuthRequired                   // handshake fails without a valid one (mTLS)
)

// TLSOptions shape the HTTPS mock.
type TLSOptions struct {
	ClientAuth ClientAuth
	HTTP1Only  bool // do not offer h2 in ALPN, so HTTP/1.1 over TLS can be tested
}

// TLSMaterial is a throw-away PKI made in memory at start: a CA, a server
// certificate for localhost, 127.0.0.1 and ::1, and a client certificate for
// mTLS tests. Nothing is written to disk by this package; the private keys
// exist only in this struct, valid for 24 hours, and trust nothing outside it.
type TLSMaterial struct {
	CAPEM         []byte
	ServerCertPEM []byte
	ClientCertPEM []byte
	ClientKeyPEM  []byte

	serverCert tls.Certificate
	caPool     *x509.CertPool
}

func newKey() (*ecdsa.PrivateKey, error) { return ecdsa.GenerateKey(elliptic.P256(), rand.Reader) }

func serial() *big.Int {
	n, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 100))
	return n
}

// NewTLSMaterial generates a fresh PKI.
func NewTLSMaterial() (*TLSMaterial, error) {
	now := time.Now()
	caKey, err := newKey()
	if err != nil {
		return nil, err
	}
	caTmpl := &x509.Certificate{
		SerialNumber: serial(), Subject: pkix.Name{CommonName: "classload mock CA"},
		NotBefore: now.Add(-time.Minute), NotAfter: now.Add(24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		return nil, err
	}
	caCert, _ := x509.ParseCertificate(caDER)

	issue := func(cn string, usage x509.ExtKeyUsage, dns []string, ips []net.IP) (certPEM, keyPEM []byte, key *ecdsa.PrivateKey, der []byte, err error) {
		key, err = newKey()
		if err != nil {
			return
		}
		tmpl := &x509.Certificate{
			SerialNumber: serial(), Subject: pkix.Name{CommonName: cn},
			NotBefore: now.Add(-time.Minute), NotAfter: now.Add(24 * time.Hour),
			KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{usage},
			DNSNames: dns, IPAddresses: ips,
		}
		der, err = x509.CreateCertificate(rand.Reader, tmpl, caCert, &key.PublicKey, caKey)
		if err != nil {
			return
		}
		certPEM = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
		kb, merr := x509.MarshalECPrivateKey(key)
		if merr != nil {
			err = merr
			return
		}
		keyPEM = pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kb})
		return
	}

	srvPEM, srvKeyPEM, _, _, err := issue("classload mock server", x509.ExtKeyUsageServerAuth,
		[]string{"localhost"}, []net.IP{net.IPv4(127, 0, 0, 1), net.IPv6loopback})
	if err != nil {
		return nil, err
	}
	cliPEM, cliKeyPEM, _, _, err := issue("classload-client", x509.ExtKeyUsageClientAuth, nil, nil)
	if err != nil {
		return nil, err
	}
	pair, err := tls.X509KeyPair(srvPEM, srvKeyPEM)
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	pool.AddCert(caCert)
	return &TLSMaterial{
		CAPEM: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}), ServerCertPEM: srvPEM,
		ClientCertPEM: cliPEM, ClientKeyPEM: cliKeyPEM, serverCert: pair, caPool: pool,
	}, nil
}

// ClientConfig returns a tls.Config that trusts this PKI. withClientCert adds
// the client certificate for mTLS.
func (m *TLSMaterial) ClientConfig(withClientCert bool) (*tls.Config, error) {
	cfg := &tls.Config{RootCAs: m.caPool, MinVersion: tls.VersionTLS12}
	if withClientCert {
		pair, err := tls.X509KeyPair(m.ClientCertPEM, m.ClientKeyPEM)
		if err != nil {
			return nil, err
		}
		cfg.Certificates = []tls.Certificate{pair}
	}
	return cfg, nil
}

// TLSServer is a running HTTPS mock.
type TLSServer struct {
	URL      string // https://127.0.0.1:port
	Material *TLSMaterial

	srv   *http.Server
	conns atomic.Int64
}

// Accepted is the number of TCP connections accepted so far; with HTTP/2,
// many requests should share few connections.
func (s *TLSServer) Accepted() int64 { return s.conns.Load() }

// Close stops the server and drops open connections.
func (s *TLSServer) Close() {
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	_ = s.srv.Shutdown(ctx)
	_ = s.srv.Close()
}

// StartTLS serves the mock over HTTPS on a loopback address (empty host means
// 127.0.0.1; any non-loopback host is refused, since the certificate and keys
// are only meant for local testing). HTTP/2 is offered unless to.HTTP1Only.
// mat may be nil, in which case a fresh PKI is made.
func StartTLS(addr string, o Options, to TLSOptions, mat *TLSMaterial) (*TLSServer, error) {
	if addr == "" {
		addr = "127.0.0.1:0"
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	if host == "" {
		host = "127.0.0.1"
	}
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		return nil, fmt.Errorf("the TLS mock only binds to loopback addresses, got %q", host)
	}
	if mat == nil {
		if mat, err = NewTLSMaterial(); err != nil {
			return nil, err
		}
	}
	cfg := &tls.Config{Certificates: []tls.Certificate{mat.serverCert}, MinVersion: tls.VersionTLS12}
	switch to.ClientAuth {
	case ClientAuthOptional:
		cfg.ClientAuth, cfg.ClientCAs = tls.VerifyClientCertIfGiven, mat.caPool
	case ClientAuthRequired:
		cfg.ClientAuth, cfg.ClientCAs = tls.RequireAndVerifyClientCert, mat.caPool
	}
	if to.HTTP1Only {
		cfg.NextProtos = []string{"http/1.1"}
	} else {
		cfg.NextProtos = []string{"h2", "http/1.1"}
	}

	ts := &TLSServer{Material: mat}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /tls/info", func(w http.ResponseWriter, r *http.Request) {
		info := map[string]any{"proto": r.Proto, "connections_accepted": ts.conns.Load()}
		if r.TLS != nil {
			info["tls_version"] = tls.VersionName(r.TLS.Version)
			info["alpn"] = r.TLS.NegotiatedProtocol
			info["cipher"] = tls.CipherSuiteName(r.TLS.CipherSuite)
			if len(r.TLS.PeerCertificates) > 0 {
				info["client_cn"] = r.TLS.PeerCertificates[0].Subject.CommonName
			}
		}
		writeJSON(w, 200, info)
	})
	mux.Handle("/", Handler0(o))

	ts.srv = &http.Server{
		Handler: mux, TLSConfig: cfg, ErrorLog: log.New(io.Discard, "", 0), // refused handshakes are expected in mTLS tests
		ReadHeaderTimeout: 10 * time.Second,
		ConnState: func(_ net.Conn, st http.ConnState) {
			if st == http.StateNew {
				ts.conns.Add(1)
			}
		},
	}
	ln, err := net.Listen("tcp", net.JoinHostPort(host, port))
	if err != nil {
		return nil, err
	}
	ts.URL = "https://" + ln.Addr().String()
	go func() { _ = ts.srv.ServeTLS(ln, "", "") }()
	return ts, nil
}

// ServeTLS is StartTLS that blocks until ctx ends. ready, when not nil, is
// called once with the running server (to print the URL or write the CA).
func ServeTLS(ctx context.Context, addr string, o Options, to TLSOptions, ready func(*TLSServer)) error {
	s, err := StartTLS(addr, o, to, nil)
	if err != nil {
		return err
	}
	defer s.Close()
	if ready != nil {
		ready(s)
	}
	<-ctx.Done()
	return nil
}
