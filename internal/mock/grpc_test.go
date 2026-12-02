package mock_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/lumiocraft/classload/internal/grpcx"
	"github.com/lumiocraft/classload/internal/metrics"
	"github.com/lumiocraft/classload/internal/mock"
	"github.com/lumiocraft/classload/internal/proto"
	"github.com/lumiocraft/classload/internal/spec"
)

// The mock's gRPC listener must answer every streaming shape with reflection
// on, so examples/grpc-echo.yaml and user scenarios can run against it.
func TestServeGRPCListener(t *testing.T) {
	ln, err := mock.Listen("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errc := make(chan error, 1)
	go func() { errc <- mock.ServeGRPCListener(ctx, ln) }()
	base := "http://" + ln.Addr().String()

	tr := grpcx.New(grpcx.Options{Timeout: 5 * time.Second})
	defer tr.Shutdown()
	do := func(step spec.Step) proto.Response {
		return tr.Do(context.Background(), proto.NewSession(1, nil), base, step)
	}

	r := do(spec.Step{GRPC: &spec.GRPCStep{RPC: "echotest.v1.Echo/Unary", Message: `{"text":"hi"}`}})
	if r.Err != metrics.ErrNone || !strings.Contains(string(r.Body), "echo:hi") {
		t.Fatalf("unary: %v %s body %s", r.Err, r.ErrMsg, r.Body)
	}
	r = do(spec.Step{GRPC: &spec.GRPCStep{RPC: "echotest.v1.Echo/ServerStream", Stream: "server", Message: `{"text":"go"}`}})
	if r.Err != metrics.ErrNone || !strings.Contains(string(r.Body), "part-2:go") {
		t.Fatalf("server stream: %v %s body %s", r.Err, r.ErrMsg, r.Body)
	}
	r = do(spec.Step{GRPC: &spec.GRPCStep{RPC: "echotest.v1.Echo/ClientStream", Stream: "client", Messages: []string{`{"text":"a"}`, `{"text":"b"}`}}})
	if r.Err != metrics.ErrNone || !strings.Contains(string(r.Body), "got:a,b") {
		t.Fatalf("client stream: %v %s body %s", r.Err, r.ErrMsg, r.Body)
	}
	r = do(spec.Step{GRPC: &spec.GRPCStep{RPC: "echotest.v1.Echo/Bidi", Stream: "bidi", Messages: []string{`{"text":"x"}`}}})
	if r.Err != metrics.ErrNone || !strings.Contains(string(r.Body), "bidi:x") {
		t.Fatalf("bidi: %v %s body %s", r.Err, r.ErrMsg, r.Body)
	}
	r = do(spec.Step{GRPC: &spec.GRPCStep{RPC: "echotest.v1.Echo/Meta", Message: `{}`, Metadata: map[string]string{"x-who": "mock"}}})
	if r.Err != metrics.ErrNone || !strings.Contains(string(r.Body), "who:mock") {
		t.Fatalf("meta: %v %s body %s", r.Err, r.ErrMsg, r.Body)
	}
	r = do(spec.Step{GRPC: &spec.GRPCStep{RPC: "echotest.v1.Echo/Fail", Message: `{}`}})
	if r.Err != metrics.ErrStatus || !strings.Contains(r.ErrMsg, "no such thing") {
		t.Fatalf("fail: %v %q, want a status failure carrying the server message", r.Err, r.ErrMsg)
	}

	cancel()
	if err := <-errc; err != nil {
		t.Fatalf("serve: %v", err)
	}
}
