package httpx

import (
	"context"
	"fmt"
	"net"
	"os"
	"syscall"
	"testing"

	"github.com/lumiocraft/classload/internal/metrics"
)

func TestClassify(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want metrics.ErrKind
	}{
		{"deadline", context.DeadlineExceeded, metrics.ErrTimeout},
		{"os deadline", os.ErrDeadlineExceeded, metrics.ErrTimeout},
		{"net timeout", &net.DNSError{IsTimeout: true}, metrics.ErrTimeout},
		{"emfile", &net.OpError{Op: "dial", Err: syscall.EMFILE}, metrics.ErrFD},
		{"enfile", fmt.Errorf("dial: %w", syscall.ENFILE), metrics.ErrFD},
		{"reset", &net.OpError{Op: "read", Err: syscall.ECONNRESET}, metrics.ErrReset},
		{"reset wrapped", fmt.Errorf("GET /: %w", syscall.ECONNRESET), metrics.ErrReset},
		{"dial refused", &net.OpError{Op: "dial", Err: syscall.ECONNREFUSED}, metrics.ErrDial},
		{"dns", &net.DNSError{Name: "gone.invalid"}, metrics.ErrNetwork},
		{"other", fmt.Errorf("boom"), metrics.ErrNetwork},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, msg := classify(c.err)
			if got != c.want {
				t.Errorf("classify(%v) = %s, want %s", c.err, got, c.want)
			}
			if msg == "" {
				t.Error("empty message")
			}
		})
	}
}

func TestClassifiedKindsCarryNoLatencySample(t *testing.T) {
	// Every failure kind classify can return must keep the latency
	// histograms clean of response-less samples.
	for _, k := range []metrics.ErrKind{metrics.ErrTimeout, metrics.ErrNetwork, metrics.ErrDial, metrics.ErrReset, metrics.ErrFD} {
		if !k.NoSample() {
			t.Errorf("%s must not record a latency sample", k)
		}
	}
}
