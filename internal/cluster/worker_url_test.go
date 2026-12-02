package cluster

import (
	"context"
	"strings"
	"testing"

	"github.com/lumiocraft/classload/internal/spec"
)

func TestWorkerURLGateRefusesUserinfoTricks(t *testing.T) {
	c, err := NewCluster(Options{Token: strings.Repeat("a", 20)})
	if err != nil {
		t.Fatal(err)
	}
	tst := &spec.Test{Target: spec.Target{BaseURL: "http://localhost:1"}}
	for _, w := range []string{"http://localhost:1@evil.example.net", "http://127.0.0.1:80@evil.example.net/x", "http://localhost%2f@evil.example.net", "http://localhost\\@evil.example.net", "http://localhost#@evil.example.net", "http://user@localhost.example.net"} {
		_, err := c.RunDetailed(context.Background(), tst, []string{w}, nil)
		if err == nil || strings.Contains(err.Error(), "no TLS and is not on loopback") || strings.Contains(err.Error(), "must start with") || strings.Contains(err.Error(), "worker address") {
			continue
		}
		t.Errorf("worker URL %q passed the TLS/loopback gate: %v", w, err)
	}
}

func TestLiteralAuthSecretIsNotSentToWorkers(t *testing.T) {
	c, err := NewCluster(Options{Token: strings.Repeat("a", 20)})
	if err != nil {
		t.Fatal(err)
	}
	tst := &spec.Test{Target: spec.Target{BaseURL: "http://localhost:1"}, Auth: &spec.Auth{Kind: "bearer", Token: "real-token-123"}}
	_, err = c.RunDetailed(context.Background(), tst, []string{"http://127.0.0.1:1"}, nil)
	if err == nil || !strings.Contains(err.Error(), "literal secret") || strings.Contains(err.Error(), "real-token-123") {
		t.Fatalf("want a refusal that does not echo the secret, got %v", err)
	}
}
