package grpcclient

import (
	"context"
	"errors"
	"io"
	"net/http"
	"sync"

	"github.com/cognelis/argocd-cli/native/api"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

type gatewayConn struct {
	lifetime context.Context
	cancel   context.CancelFunc
	opts     Options
	mu       sync.Mutex
	rpc      grpc.ClientConnInterface
	closer   io.Closer
}

func (c *gatewayConn) Invoke(ctx context.Context, method string, in, out any, opts ...grpc.CallOption) error {
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(c.lifetime, cancel)
	defer func() { stop(); cancel() }()
	md, _ := metadata.FromOutgoingContext(ctx)
	if len(opts) == 0 && len(md) == 0 {
		err := c.opts.Gateway.InvokeREST(ctx, method, c.opts.Token, in, out)
		if !errors.Is(err, api.ErrUseRPC) {
			return gatewayError(err)
		}
	}
	rpc, err := c.fallback(ctx)
	if err != nil {
		return err
	}
	return rpc.Invoke(ctx, method, in, out, opts...)
}

func gatewayError(err error) error {
	var httpErr api.HTTPError
	if errors.As(err, &httpErr) {
		code := map[int]codes.Code{
			http.StatusBadRequest: codes.InvalidArgument, http.StatusUnauthorized: codes.Unauthenticated,
			http.StatusForbidden: codes.PermissionDenied, http.StatusNotFound: codes.NotFound,
			http.StatusConflict: codes.AlreadyExists, http.StatusTooManyRequests: codes.ResourceExhausted,
			http.StatusServiceUnavailable: codes.Unavailable, http.StatusGatewayTimeout: codes.DeadlineExceeded,
		}[httpErr.Status]
		if n := codes.Code(httpErr.GRPCCode); n > codes.OK && n <= codes.Unauthenticated {
			code = n
		}
		if code == codes.OK {
			code = codes.Unknown
		}
		return status.Error(code, httpErr.Error())
	}
	return err
}

func Open(opts Options) (grpc.ClientConnInterface, io.Closer, error) {
	if opts.Gateway == nil {
		return openRPC(opts)
	}
	lifetime, cancel := context.WithCancel(context.Background())
	gateway := &gatewayConn{opts: opts, lifetime: lifetime, cancel: cancel}
	return gateway, gateway, nil
}

func (c *gatewayConn) fallback(ctx context.Context) (grpc.ClientConnInterface, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.lifetime.Err(); err != nil {
		return nil, err
	}
	if c.rpc == nil {
		ctx, cancel := context.WithCancel(ctx)
		stop := context.AfterFunc(c.lifetime, cancel)
		defer func() { stop(); cancel() }()
		protocol, err := c.opts.Gateway.RPCProtocol(ctx, c.opts.Token)
		if err != nil {
			return nil, err
		}
		opts := c.opts
		opts.Web = protocol == "grpc-web"
		c.rpc, c.closer, err = openRPC(opts)
		if err != nil {
			return nil, err
		}
	}
	return c.rpc, nil
}

func (c *gatewayConn) Close() error {
	c.cancel()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closer != nil {
		err := c.closer.Close()
		c.closer = nil
		return err
	}
	return nil
}

func (c *gatewayConn) NewStream(ctx context.Context, desc *grpc.StreamDesc, method string, opts ...grpc.CallOption) (grpc.ClientStream, error) {
	md, _ := metadata.FromOutgoingContext(ctx)
	if len(opts) != 0 || len(md) != 0 {
		rpc, err := c.fallback(ctx)
		if err != nil {
			return nil, err
		}
		return rpc.NewStream(ctx, desc, method, opts...)
	}
	return newRESTStream(ctx, c.lifetime, c.opts.Gateway, method, c.opts.Token, desc), nil
}
