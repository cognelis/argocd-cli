package api

import (
	"bytes"
	"compress/gzip"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/dynamicpb"
)

//go:embed wire.pb.gz
var wire []byte

var descriptors = sync.OnceValues(func() (*protoregistry.Files, error) {
	var files descriptorpb.FileDescriptorSet
	r, err := gzip.NewReader(bytes.NewReader(wire))
	if err != nil {
		return nil, err
	}
	defer r.Close()
	data, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	if err := proto.Unmarshal(data, &files); err != nil {
		return nil, err
	}
	return protodesc.NewFiles(&files)
})

// Invoke sends one unary operation. A fallback is possible only if the REST binder has sent nothing.
func (c *Client) Invoke(ctx context.Context, method, token string, in, out any) error {
	if err := c.InvokeREST(ctx, method, token, in, out); !errors.Is(err, ErrUseRPC) {
		return err
	}
	protocol, err := c.RPCProtocol(ctx, token)
	if err != nil {
		return err
	}
	return c.rpc(ctx, protocol, method, token, in, out)
}

// RPCProtocol negotiates with a read-only version call, never by retrying a business operation.
func (c *Client) RPCProtocol(ctx context.Context, token string) (string, error) {
	if p := c.protocol.Load(); p != nil {
		return *p, nil
	}
	protocols := []string{"grpc", "grpc-web"}
	if c.base.Path != "" {
		protocols = []string{"grpc-web"}
	}
	for _, p := range protocols {
		var version struct{ Version string }
		err := c.rpc(ctx, p, "version.VersionService.Version", token, nil, &version)
		if err == nil && version.Version != "" {
			return p, nil
		}
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
	}
	return "", errors.New("Argo CD version endpoint unavailable over RPC")
}

func lookupMethod(method string) (protoreflect.MethodDescriptor, error) {
	method = strings.Replace(strings.TrimPrefix(method, "/"), "/", ".", 1)
	files, err := descriptors()
	if err != nil {
		return nil, err
	}
	desc, err := files.FindDescriptorByName(protoreflect.FullName(method))
	if err != nil {
		return nil, err
	}
	m, ok := desc.(protoreflect.MethodDescriptor)
	if !ok {
		return nil, errors.New("unexpected Argo CD RPC method type")
	}
	return m, nil
}

func (c *Client) rpcRequest(protocol, method, token string, body any, streamType connect.StreamType) (*connect.Client[dynamicpb.Message, dynamicpb.Message], *connect.Request[dynamicpb.Message], error) {
	m, err := lookupMethod(method)
	if err != nil {
		return nil, nil, err
	}
	if m.IsStreamingClient() != (streamType == connect.StreamTypeClient) || m.IsStreamingServer() != (streamType == connect.StreamTypeServer) {
		return nil, nil, errors.New("unexpected Argo CD RPC method type")
	}
	msg := dynamicpb.NewMessage(m.Input())
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return nil, nil, err
		}
		// A typed nil request (for example an empty query map) has no fields.
		if string(data) == "null" {
			data = []byte("{}")
		}
		if err := decodeRequest(data, msg); err != nil {
			return nil, nil, errors.New("invalid RPC input")
		}
	}
	option := connect.WithGRPC()
	if protocol == "grpc-web" {
		option = connect.WithGRPCWeb()
	}
	base := c.base
	// An ingress root path is supported on REST and gRPC-Web. Native gRPC uses its canonical method path.
	if protocol == "grpc" {
		base.Path = ""
	}
	base.Path += "/" + string(m.Parent().FullName()) + "/" + string(m.Name())
	httpClient := c.http
	if protocol == "grpc" && c.h2c != nil {
		httpClient = c.h2c
	}
	client := connect.NewClient[dynamicpb.Message, dynamicpb.Message](httpClient, base.String(), option, connect.WithResponseInitializer(func(_ connect.Spec, out any) error {
		*out.(*dynamicpb.Message) = *dynamicpb.NewMessage(m.Output())
		return nil
	}))
	req := connect.NewRequest(msg)
	for key, values := range c.headers {
		for _, value := range values {
			req.Header().Add(key, value)
		}
	}
	if token != "" {
		req.Header().Set("token", token)
	}
	return client, req, nil
}

func rpcError(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	// Authentication endpoints and proxies can echo credentials in error messages.
	return connect.NewError(connect.CodeOf(err), errors.New("Argo CD RPC failed"))
}

func (c *Client) rpc(ctx context.Context, protocol, method, token string, body, result any) error {
	client, req, err := c.rpcRequest(protocol, method, token, body, connect.StreamTypeUnary)
	if err != nil {
		return err
	}
	res, err := client.CallUnary(ctx, req)
	if err != nil {
		return rpcError(ctx, err)
	}
	if c.OnRPCConnected != nil {
		c.OnRPCConnected(protocol)
	}
	if result == nil {
		return nil
	}
	data, err := json.Marshal(resourceJSON(res.Msg.ProtoReflect()))
	if err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	return dec.Decode(result)
}
