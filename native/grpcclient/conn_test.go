package grpcclient

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"connectrpc.com/connect"
	"github.com/cognelis/argocd-cli/native/api"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

func TestRESTWithWebOnlyRPC(t *testing.T) {
	const version = "/version.VersionService/Version"
	const mutate = "/test.Service/Create"
	token := rand.Text()
	var probes, writes atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/version", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"Version":"test"}`)
	})
	mux.Handle(version, connect.NewUnaryHandler(version, func(context.Context, *connect.Request[emptypb.Empty]) (*connect.Response[wrapperspb.StringValue], error) {
		probes.Add(1)
		return connect.NewResponse(wrapperspb.String("test")), nil
	}))
	mux.Handle(mutate, connect.NewUnaryHandler(mutate, func(_ context.Context, r *connect.Request[wrapperspb.StringValue]) (*connect.Response[wrapperspb.StringValue], error) {
		writes.Add(1)
		if r.Msg.Value == "denied" {
			return nil, connect.NewError(connect.CodePermissionDenied, errors.New("denied"))
		}
		return connect.NewResponse(r.Msg), nil
	}))
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Profile") != "mixed" {
			http.Error(w, "missing profile header", http.StatusForbidden)
			return
		}
		if r.Method == http.MethodPost && (!strings.HasPrefix(r.Header.Get("Content-Type"), "application/grpc-web") || r.Header.Get("token") != token) {
			w.WriteHeader(http.StatusUnsupportedMediaType)
			return
		}
		mux.ServeHTTP(w, r)
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	opts := Options{Address: srv.Listener.Addr().String(), Token: token, Headers: http.Header{"X-Profile": {"mixed"}}, TLS: &tls.Config{RootCAs: pool}, MaxMessage: 1 << 20}
	gateway, err := api.NewGateway(opts.Address, "", false, opts.TLS, opts.Headers, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer gateway.Close()
	opts.Gateway = gateway
	conn, closer, err := Open(opts)
	if err != nil {
		t.Fatal(err)
	}
	defer closer.Close()
	var info struct{ Version string }
	if err := conn.Invoke(t.Context(), version, &emptypb.Empty{}, &info); err != nil || info.Version != "test" || probes.Load() != 0 {
		t.Fatal("REST", info, err)
	}
	var reply wrapperspb.StringValue
	if err := conn.Invoke(t.Context(), mutate, wrapperspb.String("first"), &reply); err != nil || reply.Value != "first" {
		t.Fatal("RPC", reply.Value, err)
	}
	if err := conn.Invoke(t.Context(), mutate, wrapperspb.String("denied"), &reply); status.Code(err) != codes.PermissionDenied || probes.Load() != 1 || writes.Load() != 2 {
		t.Fatal("unexpected replay or missing status", err, probes.Load(), writes.Load())
	}
}

func TestDirectTransports(t *testing.T) {
	for _, web := range []bool{false, true} {
		mode := "grpc"
		if web {
			mode = "grpc-web"
		}
		t.Run(mode, func(t *testing.T) {
			token := rand.Text()
			mux := http.NewServeMux()
			const prefix = "/test.Service/"
			mux.Handle(prefix+"Unary", connect.NewUnaryHandler(prefix+"Unary", func(_ context.Context, r *connect.Request[wrapperspb.StringValue]) (*connect.Response[wrapperspb.StringValue], error) {
				if r.Msg.Value == "denied" {
					return nil, connect.NewError(connect.CodePermissionDenied, errors.New("denied"))
				}
				out := connect.NewResponse(wrapperspb.String(r.Msg.Value))
				out.Trailer().Set("trace-id", "done")
				return out, nil
			}))
			mux.Handle(prefix+"Watch", connect.NewServerStreamHandler(prefix+"Watch", func(_ context.Context, r *connect.Request[wrapperspb.StringValue], out *connect.ServerStream[wrapperspb.StringValue]) error {
				for _, value := range []string{r.Msg.Value, "next"} {
					if err := out.Send(wrapperspb.String(value)); err != nil {
						return err
					}
				}
				return nil
			}))
			mux.Handle(prefix+"Upload", connect.NewClientStreamHandler(prefix+"Upload", func(_ context.Context, stream *connect.ClientStream[wrapperspb.StringValue]) (*connect.Response[wrapperspb.StringValue], error) {
				var b strings.Builder
				for stream.Receive() {
					b.WriteString(stream.Msg().Value)
				}
				if err := stream.Err(); err != nil {
					return nil, err
				}
				return connect.NewResponse(wrapperspb.String(b.String())), nil
			}))
			var calls atomic.Int32
			serve := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				isWeb := strings.HasPrefix(r.Header.Get("Content-Type"), "application/grpc-web")
				if isWeb != web || r.Header.Get("token") != token || r.Header.Get("X-Profile") != "selected" || r.Header.Get("X-Trace") != "local" {
					http.Error(w, "bad transport", 403)
					return
				}
				if web {
					if !strings.HasPrefix(r.URL.Path, "/argo/") {
						http.NotFound(w, r)
						return
					}
					r.URL.Path = strings.TrimPrefix(r.URL.Path, "/argo")
				}
				calls.Add(1)
				mux.ServeHTTP(w, r)
			}))
			serve.EnableHTTP2 = true
			serve.StartTLS()
			defer serve.Close()
			pool := x509.NewCertPool()
			pool.AddCert(serve.Certificate())
			opts := Options{Address: serve.Listener.Addr().String(), Token: token, Web: web, Headers: http.Header{"X-Profile": {"selected"}}, TLS: &tls.Config{RootCAs: pool}, MaxMessage: 1 << 20}
			if web {
				opts.RootPath = "/argo"
			}
			conn, closer, err := Open(opts)
			if err != nil {
				t.Fatal(err)
			}
			defer closer.Close()
			ctx := metadata.AppendToOutgoingContext(t.Context(), "x-trace", "local")
			var reply wrapperspb.StringValue
			var trailers metadata.MD
			if err := conn.Invoke(ctx, prefix+"Unary", wrapperspb.String("read"), &reply, grpc.Trailer(&trailers)); err != nil || reply.Value != "read" || len(trailers.Get("trace-id")) != 1 {
				t.Fatal("unary", err, reply.Value)
			}
			if err := conn.Invoke(ctx, prefix+"Unary", wrapperspb.String("denied"), &reply); status.Code(err) != codes.PermissionDenied {
				t.Fatal("code", err)
			}
			stream, err := conn.NewStream(ctx, &grpc.StreamDesc{ServerStreams: true}, prefix+"Watch")
			if err != nil {
				t.Fatal(err)
			}
			if err := stream.SendMsg(wrapperspb.String("first")); err != nil {
				t.Fatal(err)
			}
			if err := stream.CloseSend(); err != nil {
				t.Fatal(err)
			}
			for _, want := range []string{"first", "next"} {
				var r wrapperspb.StringValue
				if err := stream.RecvMsg(&r); err != nil || r.Value != want {
					t.Fatal("watch", err, r.Value)
				}
			}
			if err := stream.RecvMsg(&reply); !errors.Is(err, io.EOF) {
				t.Fatal("EOF", err)
			}
			upload, err := conn.NewStream(ctx, &grpc.StreamDesc{ClientStreams: true}, prefix+"Upload")
			if err != nil {
				t.Fatal(err)
			}
			for _, value := range []string{"a", "b"} {
				if err := upload.SendMsg(wrapperspb.String(value)); err != nil {
					t.Fatal(err)
				}
			}
			if err := upload.CloseSend(); err != nil {
				t.Fatal(err)
			}
			if err := upload.RecvMsg(&reply); err != nil || reply.Value != "ab" {
				t.Fatal("upload", err, reply.Value)
			}
			if calls.Load() != 4 {
				t.Fatalf("sent %d requests, expected 4", calls.Load())
			}
		})
	}
}
