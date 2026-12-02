// Package grpcx is the gRPC transport: unary and client, server and
// bidirectional streaming, with no generated code. Method descriptors come
// from server reflection at run time, and messages are JSON mapped onto
// dynamic protobuf types, so body_json extracts and checks work on replies.
package grpcx

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	reflv1 "google.golang.org/grpc/reflection/grpc_reflection_v1"
	reflv1a "google.golang.org/grpc/reflection/grpc_reflection_v1alpha"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/dynamicpb"

	"github.com/lumiocraft/classload/internal/metrics"
	clproto "github.com/lumiocraft/classload/internal/proto"
	"github.com/lumiocraft/classload/internal/safety"
	"github.com/lumiocraft/classload/internal/spec"
)

// Options configure the transport.
type Options struct {
	InsecureSkipVerify bool
	Timeout            time.Duration
	// AllowHost is asked for the dial target. Return false to refuse. Nil
	// allows only the base URL host.
	AllowHost func(host string) bool
	// Control is set on the dialer (use safety.DialControlFor) so every
	// connection is checked against the resolved IP.
	Control func(network, address string, c syscall.RawConn) error
	// OnRefuse is called when a dial is refused, so the caller can stop the run.
	OnRefuse func()
}

// Transport implements clproto.Transport for "grpc".
type Transport struct {
	opt     Options
	refused atomic.Int64
	mu      sync.Mutex
	files   map[string]*protoregistry.Files // descriptor cache per base URL
}

// New builds the transport.
func New(o Options) *Transport {
	if o.Timeout == 0 {
		o.Timeout = 30 * time.Second
	}
	return &Transport{opt: o, files: map[string]*protoregistry.Files{}}
}

func (t *Transport) Name() string { return "grpc" }

// maxRecvDefault bounds how many messages a server or bidi stream reads when
// the step does not set max_recv, so a never ending stream cannot hang a VU.
const maxRecvDefault = 100

func (t *Transport) allowed(host, base string) bool {
	if t.opt.AllowHost != nil {
		return t.opt.AllowHost(host)
	}
	u, err := url.Parse(base)
	return err == nil && strings.EqualFold(u.Host, host)
}

func fail(r clproto.Response, kind metrics.ErrKind, msg string) clproto.Response {
	r.Err, r.ErrMsg = kind, safety.RedactText(msg)
	if r.Start.IsZero() {
		r.Start = time.Now()
	}
	r.End = time.Now()
	return r
}

func statusFail(r clproto.Response, err error) clproto.Response {
	st, ok := status.FromError(err)
	if !ok {
		return fail(r, metrics.ErrNetwork, err.Error())
	}
	if st.Code() == codes.OK {
		r.End = time.Now()
		return r
	}
	r.Status = int(st.Code())
	return fail(r, grpcErrKind(st.Code()), "grpc "+st.Code().String()+": "+st.Message())
}

// grpcErrKind maps a gRPC status onto the shared error classes, mirroring how
// httpx classifies: a deadline is a timeout, Unavailable is the gRPC shape of
// a connect-level failure (server down, refused, no route), a local cancel is
// network, and every code the server actively answered with is a status
// failure, the same place an unwanted HTTP 500 lands.
func grpcErrKind(c codes.Code) metrics.ErrKind {
	switch c {
	case codes.DeadlineExceeded:
		return metrics.ErrTimeout
	case codes.Unavailable:
		return metrics.ErrDial
	case codes.Canceled, codes.Unknown:
		return metrics.ErrNetwork
	default:
		return metrics.ErrStatus
	}
}

// conn returns (dialing on first use) this session's connection to base.
func (t *Transport) conn(s *clproto.Session, base string) (*grpc.ClientConn, error) {
	key := "grpc:" + base
	if c, ok := s.Conns[key].(*grpc.ClientConn); ok {
		return c, nil
	}
	u, err := url.Parse(base)
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("bad base url %q", base)
	}
	if !t.allowed(u.Host, base) {
		t.refused.Add(1)
		if t.opt.OnRefuse != nil {
			t.opt.OnRefuse()
		}
		return nil, fmt.Errorf("dial refused: host not allowed")
	}
	var creds credentials.TransportCredentials
	if u.Scheme == "https" {
		creds = credentials.NewTLS(&tls.Config{InsecureSkipVerify: t.opt.InsecureSkipVerify, MinVersion: tls.VersionTLS12})
	} else {
		creds = insecure.NewCredentials()
	}
	dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second, Control: t.opt.Control}
	c, err := grpc.NewClient(u.Host,
		grpc.WithTransportCredentials(creds),
		grpc.WithContextDialer(func(ctx context.Context, addr string) (net.Conn, error) {
			return dialer.DialContext(ctx, "tcp", addr)
		}),
	)
	if err != nil {
		return nil, err
	}
	s.Conns[key] = c
	return c, nil
}

// descriptors fetches and caches the file descriptors for base through server
// reflection. Reflection v1 is tried first, v1alpha as a fallback.
func (t *Transport) descriptors(ctx context.Context, c *grpc.ClientConn, base string) (*protoregistry.Files, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if f, ok := t.files[base]; ok {
		return f, nil
	}
	protos, err := reflectAll(ctx, c)
	if err != nil {
		return nil, err
	}
	files, err := buildFiles(protos)
	if err != nil {
		return nil, err
	}
	t.files[base] = files
	return files, nil
}

// reflReply is a reflection response normalized across the v1 and v1alpha
// wire types, which are identical in content but distinct Go types.
type reflReply struct {
	services []string
	files    [][]byte
	errCode  int32
	errMsg   string
	isErr    bool
}

type reflIO struct {
	sendList   func() error
	sendSymbol func(string) error
	recv       func() (*reflReply, error)
}

func reflectAll(ctx context.Context, c *grpc.ClientConn) ([]*descriptorpb.FileDescriptorProto, error) {
	protos, err := askReflection(reflIOV1(ctx, c))
	if err == nil {
		return protos, nil
	}
	if st, ok := status.FromError(err); !ok || st.Code() != codes.Unimplemented {
		return nil, err // a real failure, do not mask it with the fallback
	}
	return askReflection(reflIOV1alpha(ctx, c))
}

func reflIOV1(ctx context.Context, c *grpc.ClientConn) reflIO {
	var stream reflv1.ServerReflection_ServerReflectionInfoClient
	get := func() (reflv1.ServerReflection_ServerReflectionInfoClient, error) {
		if stream == nil {
			var err error
			stream, err = reflv1.NewServerReflectionClient(c).ServerReflectionInfo(ctx)
			if err != nil {
				return nil, err
			}
		}
		return stream, nil
	}
	return reflIO{
		sendList: func() error {
			s, err := get()
			if err != nil {
				return err
			}
			return s.Send(&reflv1.ServerReflectionRequest{
				MessageRequest: &reflv1.ServerReflectionRequest_ListServices{ListServices: ""}})
		},
		sendSymbol: func(name string) error {
			s, err := get()
			if err != nil {
				return err
			}
			return s.Send(&reflv1.ServerReflectionRequest{
				MessageRequest: &reflv1.ServerReflectionRequest_FileContainingSymbol{FileContainingSymbol: name}})
		},
		recv: func() (*reflReply, error) {
			s, err := get()
			if err != nil {
				return nil, err
			}
			r, err := s.Recv()
			if err != nil {
				return nil, err
			}
			if e := r.GetErrorResponse(); e != nil {
				return &reflReply{isErr: true, errCode: e.ErrorCode, errMsg: e.ErrorMessage}, nil
			}
			if l := r.GetListServicesResponse(); l != nil {
				var names []string
				for _, svc := range l.Service {
					names = append(names, svc.Name)
				}
				return &reflReply{services: names}, nil
			}
			if f := r.GetFileDescriptorResponse(); f != nil {
				return &reflReply{files: f.FileDescriptorProto}, nil
			}
			return nil, fmt.Errorf("reflection: unexpected response type")
		},
	}
}

func reflIOV1alpha(ctx context.Context, c *grpc.ClientConn) reflIO {
	var stream reflv1a.ServerReflection_ServerReflectionInfoClient
	get := func() (reflv1a.ServerReflection_ServerReflectionInfoClient, error) {
		if stream == nil {
			var err error
			stream, err = reflv1a.NewServerReflectionClient(c).ServerReflectionInfo(ctx)
			if err != nil {
				return nil, err
			}
		}
		return stream, nil
	}
	return reflIO{
		sendList: func() error {
			s, err := get()
			if err != nil {
				return err
			}
			return s.Send(&reflv1a.ServerReflectionRequest{
				MessageRequest: &reflv1a.ServerReflectionRequest_ListServices{ListServices: ""}})
		},
		sendSymbol: func(name string) error {
			s, err := get()
			if err != nil {
				return err
			}
			return s.Send(&reflv1a.ServerReflectionRequest{
				MessageRequest: &reflv1a.ServerReflectionRequest_FileContainingSymbol{FileContainingSymbol: name}})
		},
		recv: func() (*reflReply, error) {
			s, err := get()
			if err != nil {
				return nil, err
			}
			r, err := s.Recv()
			if err != nil {
				return nil, err
			}
			if e := r.GetErrorResponse(); e != nil {
				return &reflReply{isErr: true, errCode: e.ErrorCode, errMsg: e.ErrorMessage}, nil
			}
			if l := r.GetListServicesResponse(); l != nil {
				var names []string
				for _, svc := range l.Service {
					names = append(names, svc.Name)
				}
				return &reflReply{services: names}, nil
			}
			if f := r.GetFileDescriptorResponse(); f != nil {
				return &reflReply{files: f.FileDescriptorProto}, nil
			}
			return nil, fmt.Errorf("reflection: unexpected response type")
		},
	}
}

// Bounds on reflection answers: a hostile or broken server could list
// endless services or return huge descriptor sets, and the generator would
// hold them all in memory.
const (
	maxReflServices = 512
	maxReflBytes    = 32 << 20 // total descriptor bytes kept per base
)

// askReflection lists services, then asks for the file holding each one. The
// server answers with each file plus its transitive dependencies.
func askReflection(io2 reflIO) ([]*descriptorpb.FileDescriptorProto, error) {
	if err := io2.sendList(); err != nil {
		return nil, err
	}
	reply, err := io2.recv()
	if err != nil {
		return nil, err
	}
	if reply.isErr {
		return nil, status.Error(codes.Code(reply.errCode), reply.errMsg)
	}
	if len(reply.services) > maxReflServices {
		return nil, fmt.Errorf("reflection: server lists %d services, over the %d limit", len(reply.services), maxReflServices)
	}
	seen := map[string]bool{}
	total := 0
	var out []*descriptorpb.FileDescriptorProto
	for _, name := range reply.services {
		if strings.HasPrefix(name, "grpc.reflection.") {
			continue
		}
		if err := io2.sendSymbol(name); err != nil {
			return nil, err
		}
		reply, err := io2.recv()
		if err != nil {
			return nil, err
		}
		if reply.isErr {
			return nil, status.Error(codes.Code(reply.errCode), reply.errMsg)
		}
		for _, raw := range reply.files {
			total += len(raw)
			if total > maxReflBytes {
				return nil, fmt.Errorf("reflection: descriptor set is over %d bytes", maxReflBytes)
			}
			f := &descriptorpb.FileDescriptorProto{}
			if err := proto.Unmarshal(raw, f); err != nil {
				return nil, fmt.Errorf("reflection: bad descriptor: %w", err)
			}
			if !seen[f.GetName()] {
				seen[f.GetName()] = true
				out = append(out, f)
			}
		}
	}
	return out, nil
}

// buildFiles registers the reflected files, resolving dependencies first.
func buildFiles(protos []*descriptorpb.FileDescriptorProto) (*protoregistry.Files, error) {
	files := new(protoregistry.Files)
	left := append([]*descriptorpb.FileDescriptorProto(nil), protos...)
	for len(left) > 0 {
		progress := false
		var next []*descriptorpb.FileDescriptorProto
		var lastErr error
		for _, fd := range left {
			reg, err := protodesc.NewFile(fd, files)
			if err != nil {
				// a well known import may already be compiled in
				if reg, err = protodesc.NewFile(fd, protoregistry.GlobalFiles); err != nil {
					lastErr = err
					next = append(next, fd)
					continue
				}
			}
			if err := files.RegisterFile(reg); err != nil {
				lastErr = err
				next = append(next, fd)
				continue
			}
			progress = true
		}
		if !progress {
			return nil, fmt.Errorf("reflection: cannot resolve descriptor dependencies: %w", lastErr)
		}
		left = next
	}
	return files, nil
}

// method resolves pkg.Service/Method through reflection.
func (t *Transport) method(ctx context.Context, c *grpc.ClientConn, base, rpc string) (protoreflect.MethodDescriptor, error) {
	files, err := t.descriptors(ctx, c, base)
	if err != nil {
		return nil, err
	}
	svc, meth, _ := strings.Cut(rpc, "/")
	d, err := files.FindDescriptorByName(protoreflect.FullName(svc))
	if err != nil {
		return nil, status.Error(codes.Unimplemented, "service "+svc+" not found through server reflection")
	}
	sd, ok := d.(protoreflect.ServiceDescriptor)
	if !ok {
		return nil, status.Error(codes.Unimplemented, svc+" is not a service")
	}
	md := sd.Methods().ByName(protoreflect.Name(meth))
	if md == nil {
		return nil, status.Error(codes.Unimplemented, "method "+meth+" not found on service "+svc)
	}
	return md, nil
}

func parseMsg(md protoreflect.MessageDescriptor, js string) (*dynamicpb.Message, error) {
	if strings.TrimSpace(js) == "" {
		js = "{}"
	}
	m := dynamicpb.NewMessage(md)
	if err := protojson.Unmarshal([]byte(js), m); err != nil {
		return nil, fmt.Errorf("message does not match the request type: %w", err)
	}
	return m, nil
}

func marshalMsg(m proto.Message) ([]byte, error) {
	return protojson.MarshalOptions{EmitUnpopulated: true}.Marshal(m)
}

// Do runs one (already interpolated) gRPC step.
func (t *Transport) Do(ctx context.Context, s *clproto.Session, base string, step spec.Step) clproto.Response {
	var r clproto.Response
	r.Start = time.Now()
	g := step.GRPC
	if g == nil {
		return fail(r, metrics.ErrNetwork, "step has no grpc section")
	}
	c, err := t.conn(s, base)
	if err != nil {
		return fail(r, metrics.ErrNetwork, err.Error())
	}
	rctx, cancel := context.WithTimeout(ctx, t.opt.Timeout)
	defer cancel()
	md, err := t.method(rctx, c, base, g.RPC)
	if err != nil {
		return statusFail(r, err)
	}
	if len(g.Metadata) > 0 {
		pairs := metadata.New(nil)
		for k, v := range g.Metadata {
			pairs.Append(k, v)
		}
		rctx = metadata.NewOutgoingContext(rctx, pairs)
	}
	if streamKind(g) == "unary" && (md.IsStreamingClient() || md.IsStreamingServer()) {
		return fail(r, metrics.ErrNetwork,
			fmt.Sprintf("%s is a streaming method, set stream: server, client or bidi", g.RPC))
	}
	full := "/" + g.RPC
	var hdr metadata.MD
	body, sent, err := t.call(rctx, c, md, g, full, &hdr)
	r.BytesOut = int64(sent)
	if err != nil {
		return statusFail(r, err)
	}
	r.Body = body
	r.BytesIn = int64(len(body))
	r.Status = int(codes.OK)
	r.Header = http.Header(hdr)
	r.End = time.Now()
	return r
}

func streamKind(g *spec.GRPCStep) string {
	if g.Stream == "" {
		return "unary"
	}
	return g.Stream
}

// call performs the RPC and returns the reply as JSON (an array of messages
// for server and bidi streams) plus the bytes sent.
func (t *Transport) call(ctx context.Context, c *grpc.ClientConn, md protoreflect.MethodDescriptor, g *spec.GRPCStep, full string, hdr *metadata.MD) ([]byte, int, error) {
	switch g.Stream {
	case "":
		req, err := parseMsg(md.Input(), g.Message)
		if err != nil {
			return nil, len(g.Message), err
		}
		resp := dynamicpb.NewMessage(md.Output())
		err = c.Invoke(ctx, full, req, resp, grpc.Header(hdr))
		if err != nil {
			return nil, len(g.Message), err
		}
		b, err := marshalMsg(resp)
		return b, len(g.Message), err
	case "server":
		req, err := parseMsg(md.Input(), g.Message)
		if err != nil {
			return nil, len(g.Message), err
		}
		sd := &grpc.StreamDesc{StreamName: string(md.Name()), ServerStreams: true}
		stream, err := c.NewStream(ctx, sd, full)
		if err != nil {
			return nil, len(g.Message), err
		}
		if err := stream.SendMsg(req); err != nil {
			return nil, len(g.Message), err
		}
		if err := stream.CloseSend(); err != nil {
			return nil, len(g.Message), err
		}
		if h, err := stream.Header(); err == nil {
			*hdr = h
		}
		body, err := recvAll(stream, md.Output(), maxRecv(g))
		return body, len(g.Message), err
	case "client", "bidi":
		sent := 0
		sd := &grpc.StreamDesc{StreamName: string(md.Name()), ClientStreams: true, ServerStreams: g.Stream == "bidi"}
		stream, err := c.NewStream(ctx, sd, full)
		if err != nil {
			return nil, 0, err
		}
		for _, m := range g.Messages {
			req, err := parseMsg(md.Input(), m)
			if err != nil {
				return nil, sent, err
			}
			if err := stream.SendMsg(req); err != nil {
				return nil, sent, err
			}
			sent += len(m)
		}
		if err := stream.CloseSend(); err != nil {
			return nil, sent, err
		}
		if g.Stream == "client" {
			resp := dynamicpb.NewMessage(md.Output())
			if err := stream.RecvMsg(resp); err != nil {
				return nil, sent, err
			}
			b, err := marshalMsg(resp)
			return b, sent, err
		}
		if h, err := stream.Header(); err == nil {
			*hdr = h
		}
		body, err := recvAll(stream, md.Output(), maxRecv(g))
		return body, sent, err
	}
	return nil, 0, fmt.Errorf("stream %q is not server, client or bidi", g.Stream)
}

func maxRecv(g *spec.GRPCStep) int {
	if g.MaxRecv > 0 {
		return g.MaxRecv
	}
	return maxRecvDefault
}

// recvAll reads replies until the server ends the stream or the cap is hit,
// returning them as one JSON array.
func recvAll(stream grpc.ClientStream, out protoreflect.MessageDescriptor, limit int) ([]byte, error) {
	var items []json.RawMessage
	for len(items) < limit {
		resp := dynamicpb.NewMessage(out)
		err := stream.RecvMsg(resp)
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		b, err := marshalMsg(resp)
		if err != nil {
			return nil, err
		}
		items = append(items, b)
	}
	if items == nil {
		return []byte("[]"), nil
	}
	return json.Marshal(items)
}

// Close drops the session's connections.
func (t *Transport) Close(s *clproto.Session) {
	for k, v := range s.Conns {
		if strings.HasPrefix(k, "grpc:") {
			if c, ok := v.(*grpc.ClientConn); ok {
				_ = c.Close()
			}
			delete(s.Conns, k)
		}
	}
}

// Shutdown releases shared state (descriptors are cheap; connections are per session).
func (t *Transport) Shutdown() {}

// Refused is how many dials were blocked by AllowHost.
func (t *Transport) Refused() int64 { return t.refused.Load() }
