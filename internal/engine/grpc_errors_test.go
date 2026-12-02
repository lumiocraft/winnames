package engine_test

// gRPC error classes through a full engine run: a dead server must count as
// failed iterations in the dial class, not a generic network bucket.

import (
	"context"
	"net"
	"testing"

	"github.com/lumiocraft/classload/internal/engine"
	"github.com/lumiocraft/classload/internal/grpcx"
	"github.com/lumiocraft/classload/internal/metrics"
	"github.com/lumiocraft/classload/internal/proto"
	"github.com/lumiocraft/classload/internal/spec"
)

func TestGRPCDownServerCountsDialFailures(t *testing.T) {
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := lis.Addr().String()
	lis.Close()
	test := &spec.Test{
		Name:   "t",
		Target: spec.Target{BaseURL: "http://" + addr},
		Scenarios: []spec.Scenario{{Name: "s",
			Workload: spec.Workload{Model: "closed", VUs: 1, Iterations: 3},
			Steps: []spec.Step{{Name: "g", Protocol: "grpc",
				GRPC: &spec.GRPCStep{RPC: "pkg.v1.Echo/Unary", Message: "{}"}}}}},
	}
	gx := grpcx.New(grpcx.Options{})
	res, err := engine.Run(context.Background(), engine.Config{Test: test,
		Transports: map[string]proto.Transport{"grpc": gx}})
	if err != nil {
		t.Fatal(err)
	}
	tot := res.Snapshot.Total
	if tot.Count != 3 || tot.Failed != 3 {
		t.Fatalf("count=%d failed=%d, want 3/3", tot.Count, tot.Failed)
	}
	if got := tot.Errors[metrics.ErrDial]; got != 3 {
		t.Fatalf("dial errors = %d, want 3 (all errors: %v)", got, tot.Errors)
	}
	if res.Snapshot.IterationsOK != 0 {
		t.Fatalf("iterations ok = %d, want 0", res.Snapshot.IterationsOK)
	}
}
