// Package mock is the built-in local target (feature row 74): a small HTTP and
// WebSocket server with configurable latency, error rate, slow bodies and rate
// limits. Examples and classload's own tests only ever target this server.
package mock

import (
	"errors"
	"time"
)

var ErrNotImplemented = errors.New("not implemented")

// Options shape the mock's behaviour. All zero means: instant 200 OK.
type Options struct {
	Latency        time.Duration // fixed delay per request
	Jitter         time.Duration // plus uniform random 0..Jitter
	ErrorRate      float64       // fraction answered 500
	RateLimitRPS   float64       // above this a 429 is returned
	SlowBodyChunk  time.Duration // delay between body chunks on /slow
	MaxUploadBytes int64         // /upload body cap, default 1 MiB
}
