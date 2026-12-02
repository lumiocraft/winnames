package cluster

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/lumiocraft/classload/internal/engine"
	"github.com/lumiocraft/classload/internal/mock"
	"github.com/lumiocraft/classload/internal/proto"
	"github.com/lumiocraft/classload/internal/scenario"
	"github.com/lumiocraft/classload/internal/spec"
)

type stubTransport struct{}

func (stubTransport) Name() string { return "http" }
func (stubTransport) Do(ctx context.Context, s *proto.Session, base string, step spec.Step) proto.Response {
	now := time.Now()
	return proto.Response{Status: 200, Start: now, End: now}
}
func (stubTransport) Close(*proto.Session) {}
func (stubTransport) Shutdown()            {}

// A worker that runs the real engine must hand it the same safety options it
// checked the run with. Without them the engine's own re-check sees an empty
// allowlist and refuses every confirmed remote target.
func TestWorkerRunsConfirmedRemoteTarget(t *testing.T) {
	w := NewWorkerServer(WorkerOptions{
		Allow:      []string{"example.com"},
		Run:        engine.Run,
		Transports: func() map[string]proto.Transport { return map[string]proto.Transport{"http": stubTransport{}} },
	})
	tok := strings.Repeat("b", 20)
	w.SetToken(tok)
	tst := spec.Test{
		Target: spec.Target{BaseURL: "http://example.com"},
		Safety: spec.Safety{IOwnThis: true, Host: "example.com"},
		Scenarios: []spec.Scenario{{Name: "s", Workload: spec.Workload{Model: "closed", VUs: 1, Iterations: 1, Duration: spec.Duration(5 * time.Second)},
			Steps: []spec.Step{{Name: "st", HTTP: &spec.HTTPStep{Path: "/"}}}}},
	}
	body, _ := json.Marshal(RunRequest{RunID: "r1", Test: tst, YesHost: "example.com", StartAt: time.Now().UnixNano()})
	req := httptest.NewRequest("POST", "/v1/run", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+tok)
	rr := httptest.NewRecorder()
	w.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusAccepted {
		t.Fatalf("start: %d %s", rr.Code, rr.Body)
	}
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		preq := httptest.NewRequest("GET", "/v1/run/r1", nil)
		preq.Header.Set("Authorization", "Bearer "+tok)
		prr := httptest.NewRecorder()
		w.Handler().ServeHTTP(prr, preq)
		var st Status
		if err := json.Unmarshal(prr.Body.Bytes(), &st); err != nil {
			t.Fatalf("poll: %v body %s", err, prr.Body)
		}
		if st.State == StateError {
			t.Fatalf("worker refused a confirmed remote target: %s", st.Error)
		}
		if finished(st.State) {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("run did not finish")
}

// A worker with default transports must run WebSocket scenarios, not only
// HTTP: the controller can send any spec, and a missing transport fails the
// run with "no transport".
func TestWorkerRunsWebSocketScenario(t *testing.T) {
	srv := httptest.NewServer(mock.Handler0(mock.Options{}))
	defer srv.Close()
	w := NewWorkerServer(WorkerOptions{Run: engine.Run})
	tok := strings.Repeat("c", 20)
	w.SetToken(tok)
	tst := spec.Test{
		Target: spec.Target{BaseURL: srv.URL},
		Scenarios: []spec.Scenario{{Name: "s", Workload: spec.Workload{Model: "closed", VUs: 1, Iterations: 1},
			Steps: []spec.Step{
				{Name: "c", Protocol: "ws", WS: &spec.WSStep{Action: "connect", Path: "/ws"}},
				{Name: "s", Protocol: "ws", WS: &spec.WSStep{Action: "send", Message: "ping"}},
				{Name: "e", Protocol: "ws", WS: &spec.WSStep{Action: "expect"}, Checks: []spec.Check{{Kind: "body_contains", Value: "ping"}}},
				{Name: "x", Protocol: "ws", WS: &spec.WSStep{Action: "close"}},
			}}},
	}
	scenario.ApplyDefaults(&tst)
	body, _ := json.Marshal(RunRequest{RunID: "ws1", Test: tst, StartAt: time.Now().UnixNano()})
	req := httptest.NewRequest("POST", "/v1/run", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+tok)
	rr := httptest.NewRecorder()
	w.Handler().ServeHTTP(rr, req)
	if rr.Code != http.StatusAccepted {
		t.Fatalf("start: %d %s", rr.Code, rr.Body)
	}
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		preq := httptest.NewRequest("GET", "/v1/run/ws1", nil)
		preq.Header.Set("Authorization", "Bearer "+tok)
		prr := httptest.NewRecorder()
		w.Handler().ServeHTTP(prr, preq)
		var st Status
		if err := json.Unmarshal(prr.Body.Bytes(), &st); err != nil {
			t.Fatalf("poll: %v body %s", err, prr.Body)
		}
		if st.State == StateError {
			t.Fatalf("ws run errored (missing transport?): %s", st.Error)
		}
		if finished(st.State) {
			if st.Export.Total.Count != 4 || st.Export.Total.Failed != 0 || st.Export.IterationsOK != 1 {
				t.Fatalf("ws run did not complete cleanly: %+v", st.Export.Total)
			}
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("ws run did not finish")
}
