package grpcx_test

import (
	"context"
	"fmt"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc/codes"

	"github.com/lumiocraft/classload/internal/grpcx"
	"github.com/lumiocraft/classload/internal/metrics"
	"github.com/lumiocraft/classload/internal/mock"
	clproto "github.com/lumiocraft/classload/internal/proto"
	"github.com/lumiocraft/classload/internal/spec"
)

func testServer(t *testing.T) (addr string, stop func()) {
	t.Helper()
	srv, err := mock.EchoServer(true)
	if err != nil {
		t.Fatal(err)
	}
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(lis)
	return lis.Addr().String(), srv.Stop
}

func sess() *clproto.Session { return clproto.NewSession(1, nil) }

func TestGRPCUnary(t *testing.T) {
	addr, stop := testServer(t)
	defer stop()
	tr := grpcx.New(grpcx.Options{Timeout: 5 * time.Second})
	r := tr.Do(context.Background(), sess(), "http://"+addr, spec.Step{GRPC: &spec.GRPCStep{
		RPC:     "echotest.v1.Echo/Unary",
		Message: `{"text":"hello"}`,
	}})
	if r.Err != metrics.ErrNone {
		t.Fatalf("unexpected: %v %s", r.Err, r.ErrMsg)
	}
	if r.Status != 0 {
		t.Fatalf("status %d, want 0 (grpc OK)", r.Status)
	}
	if !strings.Contains(string(r.Body), "echo:hello") {
		t.Fatalf("body %s", r.Body)
	}
	if r.BytesOut == 0 || r.BytesIn == 0 {
		t.Fatalf("byte counts out=%d in=%d", r.BytesOut, r.BytesIn)
	}
}

func TestGRPCServerStream(t *testing.T) {
	addr, stop := testServer(t)
	defer stop()
	tr := grpcx.New(grpcx.Options{Timeout: 5 * time.Second})
	r := tr.Do(context.Background(), sess(), "http://"+addr, spec.Step{GRPC: &spec.GRPCStep{
		RPC: "echotest.v1.Echo/ServerStream", Stream: "server", Message: `{"text":"go"}`,
	}})
	if r.Err != metrics.ErrNone {
		t.Fatalf("unexpected: %v %s", r.Err, r.ErrMsg)
	}
	body := string(r.Body)
	for _, want := range []string{"part-0:go", "part-1:go", "part-2:go"} {
		if !strings.Contains(body, want) {
			t.Fatalf("body %s lacks %s", body, want)
		}
	}
}

func TestGRPCClientStream(t *testing.T) {
	addr, stop := testServer(t)
	defer stop()
	tr := grpcx.New(grpcx.Options{Timeout: 5 * time.Second})
	r := tr.Do(context.Background(), sess(), "http://"+addr, spec.Step{GRPC: &spec.GRPCStep{
		RPC: "echotest.v1.Echo/ClientStream", Stream: "client",
		Messages: []string{`{"text":"a"}`, `{"text":"b"}`},
	}})
	if r.Err != metrics.ErrNone {
		t.Fatalf("unexpected: %v %s", r.Err, r.ErrMsg)
	}
	if !strings.Contains(string(r.Body), "got:a,b") {
		t.Fatalf("body %s", r.Body)
	}
}

func TestGRPCBidi(t *testing.T) {
	addr, stop := testServer(t)
	defer stop()
	tr := grpcx.New(grpcx.Options{Timeout: 5 * time.Second})
	r := tr.Do(context.Background(), sess(), "http://"+addr, spec.Step{GRPC: &spec.GRPCStep{
		RPC: "echotest.v1.Echo/Bidi", Stream: "bidi",
		Messages: []string{`{"text":"x"}`, `{"text":"y"}`},
	}})
	if r.Err != metrics.ErrNone {
		t.Fatalf("unexpected: %v %s", r.Err, r.ErrMsg)
	}
	body := string(r.Body)
	if !strings.Contains(body, "bidi:x") || !strings.Contains(body, "bidi:y") {
		t.Fatalf("body %s", body)
	}
}

func TestGRPCStatusError(t *testing.T) {
	addr, stop := testServer(t)
	defer stop()
	tr := grpcx.New(grpcx.Options{Timeout: 5 * time.Second})
	r := tr.Do(context.Background(), sess(), "http://"+addr, spec.Step{GRPC: &spec.GRPCStep{
		RPC: "echotest.v1.Echo/Fail", Message: `{}`,
	}})
	if r.Err != metrics.ErrStatus {
		t.Fatalf("err %v, want ErrStatus", r.Err)
	}
	if r.Status != int(codes.NotFound) {
		t.Fatalf("status %d, want %d", r.Status, codes.NotFound)
	}
	if !strings.Contains(r.ErrMsg, "no such thing") {
		t.Fatalf("msg %q", r.ErrMsg)
	}
}

func TestGRPCUnknownServiceFailsLoudly(t *testing.T) {
	addr, stop := testServer(t)
	defer stop()
	tr := grpcx.New(grpcx.Options{Timeout: 5 * time.Second})
	r := tr.Do(context.Background(), sess(), "http://"+addr, spec.Step{GRPC: &spec.GRPCStep{
		RPC: "nosuch.v1.Nope/Unary", Message: `{}`,
	}})
	if r.Err != metrics.ErrStatus || !strings.Contains(r.ErrMsg, "not found through server reflection") {
		t.Fatalf("err %v msg %q, want status class", r.Err, r.ErrMsg)
	}
	if r.Status != int(codes.Unimplemented) {
		t.Fatalf("status %d, want %d (Unimplemented)", r.Status, codes.Unimplemented)
	}
}

func TestGRPCRefusesForeignHost(t *testing.T) {
	refused := 0
	tr := grpcx.New(grpcx.Options{
		Timeout:   5 * time.Second,
		AllowHost: func(h string) bool { return h == "allowed.test" },
		OnRefuse:  func() { refused++ },
	})
	r := tr.Do(context.Background(), sess(), "http://127.0.0.1:1", spec.Step{GRPC: &spec.GRPCStep{
		RPC: "echotest.v1.Echo/Unary", Message: `{}`,
	}})
	if r.Err != metrics.ErrNetwork {
		t.Fatalf("err %v, want ErrNetwork", r.Err)
	}
	if refused != 1 || tr.Refused() != 1 {
		t.Fatalf("refused=%d counter=%d", refused, tr.Refused())
	}
}

func TestGRPCServerDownIsDialClass(t *testing.T) {
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := lis.Addr().String()
	lis.Close() // nothing answers here
	tr := grpcx.New(grpcx.Options{Timeout: 2 * time.Second})
	r := tr.Do(context.Background(), sess(), "http://"+addr, spec.Step{GRPC: &spec.GRPCStep{
		RPC: "echotest.v1.Echo/Unary", Message: `{}`,
	}})
	if r.Err != metrics.ErrDial {
		t.Fatalf("err %v msg %q, want dial class (server down)", r.Err, r.ErrMsg)
	}
	if r.Status != int(codes.Unavailable) {
		t.Fatalf("status %d, want %d (Unavailable)", r.Status, codes.Unavailable)
	}
}

func TestGRPCDeadlineExceededIsTimeoutClass(t *testing.T) {
	addr, stop := testServer(t)
	defer stop()
	tr := grpcx.New(grpcx.Options{Timeout: 50 * time.Millisecond})
	r := tr.Do(context.Background(), sess(), "http://"+addr, spec.Step{GRPC: &spec.GRPCStep{
		RPC: "echotest.v1.Echo/Slow", Message: `{}`,
	}})
	if r.Err != metrics.ErrTimeout {
		t.Fatalf("err %v msg %q, want timeout class", r.Err, r.ErrMsg)
	}
	if r.Status != int(codes.DeadlineExceeded) {
		t.Fatalf("status %d, want %d (DeadlineExceeded)", r.Status, codes.DeadlineExceeded)
	}
}

func TestGRPCMaxRecvBoundsServerStream(t *testing.T) {
	addr, stop := testServer(t)
	defer stop()
	tr := grpcx.New(grpcx.Options{Timeout: 5 * time.Second})
	r := tr.Do(context.Background(), sess(), "http://"+addr, spec.Step{GRPC: &spec.GRPCStep{
		RPC: "echotest.v1.Echo/ServerStream", Stream: "server", Message: `{"text":"go"}`, MaxRecv: 2,
	}})
	if r.Err != metrics.ErrNone {
		t.Fatalf("unexpected: %v %s", r.Err, r.ErrMsg)
	}
	body := string(r.Body)
	if !strings.Contains(body, "part-0:go") || !strings.Contains(body, "part-1:go") {
		t.Fatalf("body %s lacks the first replies", body)
	}
	if strings.Contains(body, "part-2:go") {
		t.Fatalf("max_recv 2 must cut the stream before part-2: %s", body)
	}
}

func TestGRPCMetadataReachesServer(t *testing.T) {
	addr, stop := testServer(t)
	defer stop()
	tr := grpcx.New(grpcx.Options{Timeout: 5 * time.Second})
	r := tr.Do(context.Background(), sess(), "http://"+addr, spec.Step{GRPC: &spec.GRPCStep{
		RPC: "echotest.v1.Echo/Meta", Message: `{"text":"x"}`,
		Metadata: map[string]string{"x-who": "loadgen"},
	}})
	if r.Err != metrics.ErrNone {
		t.Fatalf("unexpected: %v %s", r.Err, r.ErrMsg)
	}
	if !strings.Contains(string(r.Body), "who:loadgen") {
		t.Fatalf("metadata did not reach the server: %s", r.Body)
	}
}

func TestGRPCMalformedMessageFailsLoudly(t *testing.T) {
	addr, stop := testServer(t)
	defer stop()
	tr := grpcx.New(grpcx.Options{Timeout: 5 * time.Second})
	r := tr.Do(context.Background(), sess(), "http://"+addr, spec.Step{GRPC: &spec.GRPCStep{
		RPC: "echotest.v1.Echo/Unary", Message: `{"no_such_field": 1}`,
	}})
	if r.Err == metrics.ErrNone {
		t.Fatal("a message that does not match the request type must fail")
	}
	if !strings.Contains(r.ErrMsg, "does not match the request type") {
		t.Fatalf("the failure must name the cause: %q", r.ErrMsg)
	}
}

func TestGRPCStreamMethodNeedsStreamFlag(t *testing.T) {
	addr, stop := testServer(t)
	defer stop()
	tr := grpcx.New(grpcx.Options{Timeout: 5 * time.Second})
	r := tr.Do(context.Background(), sess(), "http://"+addr, spec.Step{GRPC: &spec.GRPCStep{
		RPC: "echotest.v1.Echo/ServerStream", Message: `{"text":"go"}`,
	}})
	if r.Err == metrics.ErrNone || !strings.Contains(r.ErrMsg, "set stream") {
		t.Fatalf("calling a streaming method without stream: must fail with guidance: %v %q", r.Err, r.ErrMsg)
	}
}

func TestGRPCNoReflectionFailsLoudly(t *testing.T) {
	srv, err := mock.EchoServer(false) // no reflection on purpose
	if err != nil {
		t.Fatal(err)
	}
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(lis)
	defer srv.Stop()

	tr := grpcx.New(grpcx.Options{Timeout: 5 * time.Second})
	r := tr.Do(context.Background(), sess(), "http://"+lis.Addr().String(), spec.Step{GRPC: &spec.GRPCStep{
		RPC: "echotest.v1.Echo/Unary", Message: `{"text":"hi"}`,
	}})
	if r.Err == metrics.ErrNone {
		t.Fatal("a server without reflection must fail, not hang or guess")
	}
	if !strings.Contains(r.ErrMsg, "reflection") {
		t.Fatalf("the failure must name reflection as the cause: %q", r.ErrMsg)
	}
}

// countListener counts accepted connections so pooling can be measured.
type countListener struct {
	net.Listener
	accepts *int32
}

func (c *countListener) Accept() (net.Conn, error) {
	n, err := c.Listener.Accept()
	if err == nil {
		atomic.AddInt32(c.accepts, 1)
	}
	return n, err
}

func TestGRPCConnReusedWithinSession(t *testing.T) {
	srv, err := mock.EchoServer(true)
	if err != nil {
		t.Fatal(err)
	}
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var accepts int32
	cl := &countListener{Listener: lis, accepts: &accepts}
	go srv.Serve(cl)
	defer srv.Stop()

	tr := grpcx.New(grpcx.Options{Timeout: 5 * time.Second})
	defer tr.Shutdown()
	s := sess()
	step := spec.Step{GRPC: &spec.GRPCStep{RPC: "echotest.v1.Echo/Unary", Message: `{"text":"hi"}`}}
	for i := 0; i < 5; i++ {
		r := tr.Do(context.Background(), s, "http://"+lis.Addr().String(), step)
		if r.Err != metrics.ErrNone {
			t.Fatalf("call %d: %v %s", i, r.Err, r.ErrMsg)
		}
	}
	if n := atomic.LoadInt32(&accepts); n != 1 {
		t.Fatalf("5 calls in one session opened %d connections, want 1", n)
	}

	// a new session dials its own connection
	r := tr.Do(context.Background(), sess(), "http://"+lis.Addr().String(), step)
	if r.Err != metrics.ErrNone {
		t.Fatalf("second session: %v %s", r.Err, r.ErrMsg)
	}
	if n := atomic.LoadInt32(&accepts); n != 2 {
		t.Fatalf("a second session must open a second connection, accepts=%d", n)
	}
}

func TestGRPCConcurrentSessions(t *testing.T) {
	addr, stop := testServer(t)
	defer stop()
	tr := grpcx.New(grpcx.Options{Timeout: 5 * time.Second})
	defer tr.Shutdown()
	var wg sync.WaitGroup
	errs := make(chan error, 32)
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			s := sess()
			for j := 0; j < 5; j++ {
				r := tr.Do(context.Background(), s, "http://"+addr, spec.Step{GRPC: &spec.GRPCStep{
					RPC: "echotest.v1.Echo/Unary", Message: `{"text":"x"}`,
				}})
				if r.Err != metrics.ErrNone {
					errs <- fmt.Errorf("vu %d call %d: %v %s", i, j, r.Err, r.ErrMsg)
					return
				}
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}
