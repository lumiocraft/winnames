package grpcx_test

import (
	"context"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/reflection"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/dynamicpb"

	"github.com/lumiocraft/classload/internal/grpcx"
	"github.com/lumiocraft/classload/internal/metrics"
	clproto "github.com/lumiocraft/classload/internal/proto"
	"github.com/lumiocraft/classload/internal/spec"
)

// echoProto is a small service with one method per streaming shape, built as
// a descriptor at test time so no codegen is needed.
func echoFile(t *testing.T) protoreflect.FileDescriptor {
	t.Helper()
	str := descriptorpb.FieldDescriptorProto_TYPE_STRING
	msg := func(name, field string) *descriptorpb.DescriptorProto {
		return &descriptorpb.DescriptorProto{
			Name: proto.String(name),
			Field: []*descriptorpb.FieldDescriptorProto{{
				Name: proto.String(field), Number: proto.Int32(1),
				Type: &str, JsonName: proto.String(field),
			}},
		}
	}
	mtd := func(name string, cs, ss bool) *descriptorpb.MethodDescriptorProto {
		return &descriptorpb.MethodDescriptorProto{
			Name:            proto.String(name),
			InputType:       proto.String(".echotest.v1.EchoRequest"),
			OutputType:      proto.String(".echotest.v1.EchoReply"),
			ClientStreaming: proto.Bool(cs),
			ServerStreaming: proto.Bool(ss),
		}
	}
	fd := &descriptorpb.FileDescriptorProto{
		Name:        proto.String("echotest/v1/echo.proto"),
		Package:     proto.String("echotest.v1"),
		Syntax:      proto.String("proto3"),
		MessageType: []*descriptorpb.DescriptorProto{msg("EchoRequest", "text"), msg("EchoReply", "text")},
		Service: []*descriptorpb.ServiceDescriptorProto{{
			Name: proto.String("Echo"),
			Method: []*descriptorpb.MethodDescriptorProto{
				mtd("Unary", false, false),
				mtd("ServerStream", false, true),
				mtd("ClientStream", true, false),
				mtd("Bidi", true, true),
				mtd("Fail", false, false),
				mtd("Slow", false, false),
				mtd("Meta", false, false),
			},
		}},
	}
	if f, err := protoregistry.GlobalFiles.FindFileByPath("echotest/v1/echo.proto"); err == nil {
		return f // registered by an earlier test in this process
	}
	f, err := protodesc.NewFile(fd, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := protoregistry.GlobalFiles.RegisterFile(f); err != nil {
		t.Fatal(err)
	}
	return f
}

type echoSvc struct {
	file protoreflect.FileDescriptor
}

func (e *echoSvc) desc() (in, out protoreflect.MessageDescriptor) {
	svc := e.file.Services().ByName("Echo")
	m := svc.Methods().ByName("Unary")
	return m.Input(), m.Output()
}

func reply(text string, out protoreflect.MessageDescriptor) *dynamicpb.Message {
	m := dynamicpb.NewMessage(out)
	m.Set(out.Fields().ByName("text"), protoreflect.ValueOfString(text))
	return m
}

func textOf(m proto.Message, md protoreflect.MessageDescriptor) string {
	return m.ProtoReflect().Get(md.Fields().ByName("text")).String()
}

// registerEcho wires the echo service onto srv with manual descriptors whose
// handlers decode into dynamic messages.
func registerEcho(srv *grpc.Server, file protoreflect.FileDescriptor) {
	in, out := (&echoSvc{file: file}).desc()
	sd := grpc.ServiceDesc{
		ServiceName: "echotest.v1.Echo",
		HandlerType: (*any)(nil),
		Methods: []grpc.MethodDesc{
			{MethodName: "Unary", Handler: func(s any, ctx context.Context, dec func(any) error, _ grpc.UnaryServerInterceptor) (any, error) {
				req := dynamicpb.NewMessage(in)
				if err := dec(req); err != nil {
					return nil, err
				}
				return reply("echo:"+textOf(req, in), out), nil
			}},
			{MethodName: "Slow", Handler: func(s any, ctx context.Context, dec func(any) error, _ grpc.UnaryServerInterceptor) (any, error) {
				req := dynamicpb.NewMessage(in)
				if err := dec(req); err != nil {
					return nil, err
				}
				time.Sleep(300 * time.Millisecond)
				return reply("slow", out), nil
			}},
			{MethodName: "Fail", Handler: func(s any, ctx context.Context, dec func(any) error, _ grpc.UnaryServerInterceptor) (any, error) {
				req := dynamicpb.NewMessage(in)
				if err := dec(req); err != nil {
					return nil, err
				}
				return nil, status.Error(codes.NotFound, "no such thing")
			}},
			{MethodName: "Meta", Handler: func(s any, ctx context.Context, dec func(any) error, _ grpc.UnaryServerInterceptor) (any, error) {
				req := dynamicpb.NewMessage(in)
				if err := dec(req); err != nil {
					return nil, err
				}
				who := ""
				if md, ok := metadata.FromIncomingContext(ctx); ok {
					who = strings.Join(md.Get("x-who"), ",")
				}
				return reply("who:"+who, out), nil
			}},
		},
		Streams: []grpc.StreamDesc{
			{StreamName: "ServerStream", ServerStreams: true, Handler: func(s any, stream grpc.ServerStream) error {
				req := dynamicpb.NewMessage(in)
				if err := stream.RecvMsg(req); err != nil {
					return err
				}
				for i := 0; i < 3; i++ {
					if err := stream.SendMsg(reply(fmt.Sprintf("part-%d:%s", i, textOf(req, in)), out)); err != nil {
						return err
					}
				}
				return nil
			}},
			{StreamName: "ClientStream", ClientStreams: true, Handler: func(s any, stream grpc.ServerStream) error {
				var parts []string
				for {
					req := dynamicpb.NewMessage(in)
					err := stream.RecvMsg(req)
					if err != nil {
						break
					}
					parts = append(parts, textOf(req, in))
				}
				return stream.SendMsg(reply("got:"+strings.Join(parts, ","), out))
			}},
			{StreamName: "Bidi", ClientStreams: true, ServerStreams: true, Handler: func(s any, stream grpc.ServerStream) error {
				for {
					req := dynamicpb.NewMessage(in)
					err := stream.RecvMsg(req)
					if err != nil {
						return nil
					}
					if err := stream.SendMsg(reply("bidi:"+textOf(req, in), out)); err != nil {
						return err
					}
				}
			}},
		},
		Metadata: "echotest/v1/echo.proto",
	}
	srv.RegisterService(&sd, nil)
}

func testServer(t *testing.T) (addr string, stop func()) {
	t.Helper()
	file := echoFile(t)
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer()
	registerEcho(srv, file)
	reflection.Register(srv)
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
	file := echoFile(t)
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer()
	registerEcho(srv, file) // no reflection.Register on purpose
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
