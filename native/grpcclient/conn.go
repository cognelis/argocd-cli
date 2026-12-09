// Package grpcclient connects generated service clients directly to the Argo CD API.
package grpcclient

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"

	"connectrpc.com/connect"
	"github.com/cognelis/argocd-cli/native/api"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/protoadapt"
	"google.golang.org/protobuf/types/known/emptypb"
)

type Options struct {
	Gateway                             *api.Client
	HTTPRetries                         int
	Address, RootPath, Token, UserAgent string
	Web, Plaintext                      bool
	TLS                                 *tls.Config
	Headers                             http.Header
	MaxMessage                          int
}

// Open returns the same generated client interface for HTTP/2 gRPC and gRPC-Web.
// Both transports connect to the remote endpoint without a local proxy or an Argo CD process.
func openRPC(opts Options) (grpc.ClientConnInterface, io.Closer, error) {
	base, err := url.Parse("https://" + opts.Address)
	if err != nil || base.Host != opts.Address || base.Hostname() == "" || base.User != nil || base.ForceQuery {
		return nil, nil, errors.New("invalid Argo CD RPC server")
	}
	h := opts.Headers.Clone()
	if h == nil {
		h = make(http.Header)
	}
	h.Set("token", opts.Token)
	if !opts.Web && opts.RootPath == "" {
		var creds credentials.TransportCredentials = insecure.NewCredentials()
		if !opts.Plaintext {
			creds = credentials.NewTLS(opts.TLS)
		}
		md := toMetadata(h)
		addHeaders := func(ctx context.Context) context.Context {
			old, _ := metadata.FromOutgoingContext(ctx)
			return metadata.NewOutgoingContext(ctx, metadata.Join(old, md))
		}
		address := base.Host
		if base.Port() == "" {
			port := "443"
			if opts.Plaintext {
				port = "80"
			}
			address = net.JoinHostPort(base.Hostname(), port)
		}
		conn, err := grpc.NewClient("passthrough:///"+address,
			grpc.WithTransportCredentials(creds), grpc.WithUserAgent(opts.UserAgent),
			grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(opts.MaxMessage), grpc.MaxCallSendMsgSize(opts.MaxMessage)),
			grpc.WithUnaryInterceptor(func(ctx context.Context, method string, in, out any, cc *grpc.ClientConn, invoke grpc.UnaryInvoker, flags ...grpc.CallOption) error {
				return invoke(addHeaders(ctx), method, in, out, cc, flags...)
			}),
			grpc.WithStreamInterceptor(func(ctx context.Context, desc *grpc.StreamDesc, cc *grpc.ClientConn, method string, stream grpc.Streamer, flags ...grpc.CallOption) (grpc.ClientStream, error) {
				return stream(addHeaders(ctx), desc, cc, method, flags...)
			}))
		if err != nil {
			return nil, nil, err
		}
		return conn, conn, nil
	}
	if opts.Plaintext {
		base.Scheme = "http"
	}
	base.Path = strings.TrimRight(opts.RootPath, "/")
	transport := api.HTTPTransport(opts.TLS, opts.HTTPRetries)
	if opts.UserAgent != "" {
		h.Set("User-Agent", opts.UserAgent)
	}
	lifetime, cancel := context.WithCancel(context.Background())
	conn := &webConn{lifetime: lifetime, cancel: cancel, base: *base, header: h, limit: opts.MaxMessage, client: &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	return conn, conn, nil
}

func toMetadata(h http.Header) metadata.MD {
	md := metadata.MD{}
	for key, values := range h {
		md.Set(key, values...)
	}
	return md
}

type webConn struct {
	lifetime context.Context
	cancel   context.CancelFunc
	base     url.URL
	client   *http.Client
	header   http.Header
	limit    int
}

func (c *webConn) Close() error { c.cancel(); c.client.CloseIdleConnections(); return nil }

func (c *webConn) callContext(ctx context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(c.lifetime, cancel)
	return ctx, func() { stop(); cancel() }
}

// The generated API uses both protobuf v1 and v2 Go types.
type wireCodec struct{}

func (wireCodec) Name() string { return "proto" }
func message(v any) (proto.Message, error) {
	if wrapped, ok := v.(*any); ok {
		v = *wrapped
	}
	switch m := v.(type) {
	case proto.Message:
		return m, nil
	case protoadapt.MessageV1:
		return protoadapt.MessageV2Of(m), nil
	}
	return nil, errors.New("expected a protobuf message")
}
func (wireCodec) Marshal(v any) ([]byte, error) {
	if a, ok := v.(*any); ok {
		v = *a
	}
	if m, ok := v.(interface{ Marshal() ([]byte, error) }); ok {
		return m.Marshal()
	}
	m, err := message(v)
	if err != nil {
		return nil, err
	}
	return proto.Marshal(m)
}
func (wireCodec) Unmarshal(data []byte, v any) error {
	if a, ok := v.(*any); ok {
		v = *a
	}
	if m, ok := v.(interface{ Unmarshal([]byte) error }); ok {
		return m.Unmarshal(data)
	}
	m, err := message(v)
	if err != nil {
		return err
	}
	return proto.Unmarshal(data, m)
}

func (c *webConn) method(method string, out any) *connect.Client[any, any] {
	u := c.base
	u.Path += method
	return connect.NewClient[any, any](c.client, u.String(), connect.WithGRPCWeb(), connect.WithCodec(wireCodec{}), connect.WithReadMaxBytes(c.limit), connect.WithSendMaxBytes(c.limit), connect.WithResponseInitializer(func(_ connect.Spec, msg any) error { *msg.(*any) = out; return nil }))
}
func (c *webConn) headers(ctx context.Context, h http.Header) {
	for k, vs := range c.header {
		for _, v := range vs {
			h.Add(k, v)
		}
	}
	md, _ := metadata.FromOutgoingContext(ctx)
	for k, vs := range md {
		if k == "token" {
			continue
		}
		for _, v := range vs {
			h.Add(k, v)
		}
	}
}
func webError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, io.EOF) {
		return io.EOF
	}
	var rpc *connect.Error
	if errors.As(err, &rpc) {
		return status.Error(codes.Code(rpc.Code()), rpc.Message())
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return status.FromContextError(err).Err()
	}
	return err
}

func (c *webConn) Invoke(ctx context.Context, method string, in, out any, opts ...grpc.CallOption) error {
	ctx, cancel := c.callContext(ctx)
	defer cancel()
	req := connect.NewRequest(&in)
	c.headers(ctx, req.Header())
	res, err := c.method(method, out).CallUnary(ctx, req)
	if err != nil {
		return webError(err)
	}
	for _, opt := range opts {
		switch o := opt.(type) {
		case grpc.HeaderCallOption:
			*o.HeaderAddr = toMetadata(res.Header())
		case grpc.TrailerCallOption:
			*o.TrailerAddr = toMetadata(res.Trailer())
		}
	}
	return nil
}

type webStream struct {
	cancel         context.CancelFunc
	singleResponse bool
	complete       bool
	ctx            context.Context
	parent         *webConn
	method         *connect.Client[any, any]
	conn           connect.StreamingClientConn
	singleRequest  bool
}

func (c *webConn) NewStream(ctx context.Context, desc *grpc.StreamDesc, method string, _ ...grpc.CallOption) (grpc.ClientStream, error) {
	ctx, cancel := c.callContext(ctx)
	s := &webStream{ctx: ctx, cancel: cancel, singleResponse: !desc.ServerStreams, parent: c, method: c.method(method, nil), singleRequest: !desc.ClientStreams}
	var err error
	if desc.ClientStreams {
		if desc.ServerStreams {
			s.conn, err = s.method.CallBidiStream(ctx).Conn()
		} else {
			s.conn, err = s.method.CallClientStream(ctx).Conn()
		}
		if err != nil {
			s.cancel()
			return nil, webError(err)
		}
		c.headers(ctx, s.conn.RequestHeader())
	}
	return s, nil
}
func (s *webStream) Context() context.Context { return s.ctx }
func (s *webStream) Header() (metadata.MD, error) {
	if s.conn == nil {
		return nil, status.Error(codes.FailedPrecondition, "send the stream request before reading headers")
	}
	return toMetadata(s.conn.ResponseHeader()), nil
}
func (s *webStream) Trailer() metadata.MD {
	if s.conn == nil {
		return nil
	}
	return toMetadata(s.conn.ResponseTrailer())
}
func (s *webStream) CloseSend() error {
	if s.singleRequest {
		return nil
	}
	return webError(s.conn.CloseRequest())
}
func (s *webStream) SendMsg(v any) error {
	if !s.singleRequest {
		return webError(s.conn.Send(v))
	}
	if s.conn != nil {
		return status.Error(codes.FailedPrecondition, "server stream already started")
	}
	req := connect.NewRequest(&v)
	s.parent.headers(s.ctx, req.Header())
	stream, err := s.method.CallServerStream(s.ctx, req)
	if err != nil {
		s.cancel()
		return webError(err)
	}
	s.conn, err = stream.Conn()
	return webError(err)
}
func (s *webStream) RecvMsg(v any) error {
	if s.conn == nil {
		return status.Error(codes.FailedPrecondition, "missing stream request")
	}
	if s.complete {
		return io.EOF
	}
	err := s.conn.Receive(v)
	if err == nil && s.singleResponse {
		// Check the trailers after the last message; they may carry an RPC error.
		var extra emptypb.Empty
		switch tail := s.conn.Receive(&extra); {
		case errors.Is(tail, io.EOF):
		case tail != nil:
			err = tail
		default:
			err = status.Error(codes.Internal, "multiple responses to a client-streaming call")
		}
	}
	if err != nil || s.singleResponse {
		s.complete = true
		_ = s.conn.CloseResponse()
		s.cancel()
	}
	return webError(err)
}
