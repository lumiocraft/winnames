package e2e

import (
	"context"
	"testing"
	"time"

	"github.com/lumiocraft/classload/internal/engine"
	"github.com/lumiocraft/classload/internal/mock"
	"github.com/lumiocraft/classload/internal/spec"
)

// TestGRPCAgainstMock runs examples/grpc-echo.yaml's scenario through the
// engine against the mock's gRPC listener: the example a user can run with
// `classload mock --grpc` has to pass here first.
func TestGRPCAgainstMock(t *testing.T) {
	needEngine(t)
	ln, err := mock.Listen("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() {
		if err := mock.ServeGRPCListener(ctx, ln); err != nil {
			t.Errorf("grpc mock: %v", err)
		}
	}()
	base := "http://" + ln.Addr().String()

	res, _ := mustRun(t, oneScenario(base, spec.Scenario{
		Name:     "echo",
		Workload: spec.Workload{Model: "closed", VUs: 2, Iterations: 5},
		Steps: []spec.Step{
			{Name: "unary", Protocol: "grpc", GRPC: &spec.GRPCStep{RPC: "echotest.v1.Echo/Unary", Message: `{"text": "hello"}`},
				Checks: []spec.Check{status("0"), {Kind: "body_contains", Value: "echo:hello"}}},
			{Name: "watch", Protocol: "grpc", GRPC: &spec.GRPCStep{RPC: "echotest.v1.Echo/ServerStream", Stream: "server", Message: `{"text": "go"}`, MaxRecv: 10},
				Checks: []spec.Check{status("0")}},
		},
	}), nil, 20*time.Second)

	tot := res.Snapshot.Total
	if want := int64(5 * 2); tot.Count != want {
		t.Errorf("count %d, want %d (5 iterations in total x 2 steps)", tot.Count, want)
	}
	if tot.Failed != 0 || res.State != engine.StateDone {
		t.Errorf("state=%s failed=%d, want done and 0: %v", res.State, tot.Failed, res.Snapshot.Total.Errors)
	}
	if res.Snapshot.ChecksFailed != 0 || res.Snapshot.ChecksPassed == 0 {
		t.Errorf("checks passed=%d failed=%d", res.Snapshot.ChecksPassed, res.Snapshot.ChecksFailed)
	}
}
