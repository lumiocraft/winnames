package httpx

import (
	"context"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/lumiocraft/classload/internal/metrics"
)

func TestDialCauseNamesRefusedConnection(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close() // nothing listens there any more
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", "http://"+addr+"/", nil)
	_, derr := http.DefaultClient.Do(req)
	if derr == nil {
		t.Fatal("expected a dial error")
	}
	kind, msg := classify(derr)
	if kind != metrics.ErrDial {
		t.Fatalf("kind %v", kind)
	}
	if !strings.Contains(msg, "connection refused to "+addr) {
		t.Errorf("message %q does not name the refused address", msg)
	}
}

func TestDialCauseNamesUnresolvableHost(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", "http://no-such-host.invalid/", nil)
	_, derr := http.DefaultClient.Do(req)
	if derr == nil {
		t.Skip("resolver answered")
	}
	kind, msg := classify(derr)
	if kind == metrics.ErrDial && !strings.Contains(msg, "cannot resolve host no-such-host.invalid") {
		t.Errorf("message %q does not name the host", msg)
	}
}

func TestTimeoutCauseIsPlain(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Nanosecond)
	defer cancel()
	time.Sleep(time.Millisecond)
	kind, msg := classify(ctx.Err())
	if kind != metrics.ErrTimeout || !strings.Contains(msg, "no response within request_timeout") {
		t.Fatalf("%v %q", kind, msg)
	}
}
