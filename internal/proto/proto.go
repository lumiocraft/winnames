// Package proto defines what a protocol transport (HTTP, WebSocket, later
// SSE and gRPC) must provide so the engine can run any Step through it.
package proto

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/lumiocraft/classload/internal/metrics"
	"github.com/lumiocraft/classload/internal/spec"
)

// Session is the state one virtual user carries across steps and iterations:
// variables (extracted values, feeder fields), cookies, and open connections.
// The engine creates one Session per VU and hands it to every Transport call.
type Session struct {
	VU   int
	Vars map[string]string
	Jar  http.CookieJar
	mu   sync.Mutex
	// Conns holds per-VU protocol state keyed by transport name, for example
	// the open WebSocket. A transport stores whatever it needs here and
	// closes it in Close.
	Conns map[string]any
}

// NewSession returns an empty session for a VU.
func NewSession(vu int, jar http.CookieJar) *Session {
	return &Session{VU: vu, Vars: map[string]string{}, Jar: jar, Conns: map[string]any{}}
}

// Set and Get are safe for concurrent use.
func (s *Session) Set(k, v string) { s.mu.Lock(); s.Vars[k] = v; s.mu.Unlock() }
func (s *Session) Get(k string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.Vars[k]
	return v, ok
}

// Response is what a transport returns for one step. Body may be nil when no
// extract or check needs it, so transports should avoid buffering large
// bodies they do not need (they still must drain and count them).
type Response struct {
	Status   int
	Header   http.Header
	Body     []byte
	BytesIn  int64
	BytesOut int64
	Err      metrics.ErrKind
	ErrMsg   string
	Start    time.Time // when the request was actually sent
	End      time.Time // when the response was fully read
}

// Transport runs one Step for one Session. Implementations must be safe for
// concurrent use by many sessions and must honour ctx cancellation.
type Transport interface {
	// Name is the protocol key used in Step.Protocol: "http", "ws".
	Name() string
	// Do performs the step. It never panics on bad input; it returns Err.
	Do(ctx context.Context, s *Session, base string, step spec.Step) Response
	// Close releases a session's connections (called when the VU stops).
	Close(s *Session)
	// Shutdown releases shared resources (connection pools) at end of run.
	Shutdown()
}
