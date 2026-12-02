package mock

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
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
)

// echotest.v1.Echo is the mock's gRPC service: one method per streaming shape
// plus Fail, Slow and Meta, so examples and tests can drive the grpc step
// against the built-in target. The file descriptor is built at runtime, so no
// codegen is needed.

var echoReg struct {
	sync.Once
	file protoreflect.FileDescriptor
	err  error
}

func echoFile() (protoreflect.FileDescriptor, error) {
	echoReg.Once.Do(func() {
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
		f, err := protodesc.NewFile(fd, nil)
		if err != nil {
			echoReg.err = err
			return
		}
		// Another copy (for example a test binary with two registrations) is
		// fine: reuse the first one.
		if err := protoregistry.GlobalFiles.RegisterFile(f); err != nil {
			if got, gerr := protoregistry.GlobalFiles.FindFileByPath("echotest/v1/echo.proto"); gerr == nil {
				echoReg.file = got
				return
			}
			echoReg.err = err
			return
		}
		echoReg.file = f
	})
	return echoReg.file, echoReg.err
}

func echoTypes(f protoreflect.FileDescriptor) (in, out protoreflect.MessageDescriptor) {
	m := f.Services().ByName("Echo").Methods().ByName("Unary")
	return m.Input(), m.Output()
}

func echoReply(text string, out protoreflect.MessageDescriptor) *dynamicpb.Message {
	m := dynamicpb.NewMessage(out)
	m.Set(out.Fields().ByName("text"), protoreflect.ValueOfString(text))
	return m
}

func echoText(m proto.Message, md protoreflect.MessageDescriptor) string {
	return m.ProtoReflect().Get(md.Fields().ByName("text")).String()
}

// EchoServer builds a gRPC server with the echotest.v1.Echo service. With
// reflect true it also registers server reflection, which the grpc step needs
// for method descriptors. Methods:
//
//	Unary        echoes "echo:<text>"
//	ServerStream sends three replies "part-0..2:<text>"
//	ClientStream answers "got:<comma joined texts>"
//	Bidi         answers each message with "bidi:<text>" until the client closes
//	Fail         always NotFound "no such thing"
//	Slow         answers "slow" after 300 ms
//	Meta         echoes the x-who metadata value as "who:<value>"
func EchoServer(reflect bool) (*grpc.Server, error) {
	file, err := echoFile()
	if err != nil {
		return nil, err
	}
	in, out := echoTypes(file)
	sd := grpc.ServiceDesc{
		ServiceName: "echotest.v1.Echo",
		HandlerType: (*any)(nil),
		Methods: []grpc.MethodDesc{
			{MethodName: "Unary", Handler: func(s any, ctx context.Context, dec func(any) error, _ grpc.UnaryServerInterceptor) (any, error) {
				req := dynamicpb.NewMessage(in)
				if err := dec(req); err != nil {
					return nil, err
				}
				return echoReply("echo:"+echoText(req, in), out), nil
			}},
			{MethodName: "Slow", Handler: func(s any, ctx context.Context, dec func(any) error, _ grpc.UnaryServerInterceptor) (any, error) {
				req := dynamicpb.NewMessage(in)
				if err := dec(req); err != nil {
					return nil, err
				}
				time.Sleep(300 * time.Millisecond)
				return echoReply("slow", out), nil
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
				return echoReply("who:"+who, out), nil
			}},
		},
		Streams: []grpc.StreamDesc{
			{StreamName: "ServerStream", ServerStreams: true, Handler: func(s any, stream grpc.ServerStream) error {
				req := dynamicpb.NewMessage(in)
				if err := stream.RecvMsg(req); err != nil {
					return err
				}
				for i := 0; i < 3; i++ {
					if err := stream.SendMsg(echoReply(fmt.Sprintf("part-%d:%s", i, echoText(req, in)), out)); err != nil {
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
					parts = append(parts, echoText(req, in))
				}
				return stream.SendMsg(echoReply("got:"+strings.Join(parts, ","), out))
			}},
			{StreamName: "Bidi", ClientStreams: true, ServerStreams: true, Handler: func(s any, stream grpc.ServerStream) error {
				for {
					req := dynamicpb.NewMessage(in)
					err := stream.RecvMsg(req)
					if err != nil {
						return nil
					}
					if err := stream.SendMsg(echoReply("bidi:"+echoText(req, in), out)); err != nil {
						return err
					}
				}
			}},
		},
		Metadata: "echotest/v1/echo.proto",
	}
	srv := grpc.NewServer()
	srv.RegisterService(&sd, nil)
	if reflect {
		reflection.Register(srv)
	}
	return srv, nil
}

// ServeGRPC serves the echotest.v1.Echo service with reflection on addr until
// ctx ends. The loopback rules of Listen apply: an addr with no host binds to
// 127.0.0.1.
func ServeGRPC(ctx context.Context, addr string) error {
	ln, err := Listen(addr)
	if err != nil {
		return err
	}
	return ServeGRPCListener(ctx, ln)
}

// ServeGRPCListener is ServeGRPC on an already open listener, so a caller can
// read the chosen port first.
func ServeGRPCListener(ctx context.Context, ln net.Listener) error {
	srv, err := EchoServer(true)
	if err != nil {
		_ = ln.Close()
		return err
	}
	go func() {
		<-ctx.Done()
		srv.Stop()
	}()
	if err := srv.Serve(ln); err != nil && !errors.Is(err, grpc.ErrServerStopped) {
		return err
	}
	return nil
}
