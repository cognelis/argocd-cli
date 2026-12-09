package api

import (
	"context"
	"encoding/json"
	"errors"
	"google.golang.org/protobuf/types/dynamicpb"
	"io"

	"connectrpc.com/connect"
)

// NextEvent decodes one grpc-gateway server-stream frame and preserves the gRPC error code.
func NextEvent(reader *json.Decoder) (json.RawMessage, error) {
	var frame struct {
		Result json.RawMessage
		Error  *struct {
			Code int `json:"grpc_code"`
		}
	}
	if err := reader.Decode(&frame); err != nil {
		return nil, err
	}
	if frame.Error != nil {
		code := connect.Code(frame.Error.Code)
		if code < connect.CodeCanceled || code > connect.CodeUnauthenticated {
			code = connect.CodeUnknown
		}
		return nil, connect.NewError(code, errors.New("Argo CD stream failed"))
	}
	if len(frame.Result) == 0 {
		return nil, errors.New("missing Argo CD stream result")
	}
	return frame.Result, nil
}

// Watch delivers one server-stream event at a time. A callback error also closes the response.
func (c *Client) Watch(ctx context.Context, method, token string, in any, receive func(json.RawMessage) error) error {
	if c.protocol.Load() == nil {
		resp, err := c.StreamREST(ctx, method, token, in, nil)
		if err == nil {
			defer resp.Body.Close()
			reader := json.NewDecoder(resp.Body)
			for {
				data, err := NextEvent(reader)
				if errors.Is(err, io.EOF) {
					return nil
				}
				if err != nil {
					return err
				}
				if err := receive(data); err != nil {
					return err
				}
			}
		}
		if !errors.Is(err, ErrUseRPC) {
			return err
		}
	}
	protocol, err := c.RPCProtocol(ctx, token)
	if err != nil {
		return err
	}
	client, req, err := c.rpcRequest(protocol, method, token, in, connect.StreamTypeServer)
	if err != nil {
		return err
	}
	stream, err := client.CallServerStream(ctx, req)
	if err != nil {
		return rpcError(ctx, err)
	}
	defer stream.Close()
	for stream.Receive() {
		data, err := json.Marshal(resourceJSON(stream.Msg().ProtoReflect()))
		if err != nil {
			return err
		}
		if err := receive(data); err != nil {
			return err
		}
	}
	return rpcError(ctx, stream.Err())
}

// Upload uses protobuf for the manifest stream. The Argo JSON gateway decodes
// with encoding/json and cannot populate the query/chunk protobuf oneof.
func (c *Client) Upload(ctx context.Context, method, token string, produce func(send func(any) error) error, out any) error {
	protocol, err := c.RPCProtocol(ctx, token)
	if err != nil {
		return errors.New("server-side manifest generation requires a gRPC or gRPC-Web endpoint")
	}
	client, req, err := c.rpcRequest(protocol, method, token, nil, connect.StreamTypeClient)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stream := client.CallClientStream(ctx)
	for k, values := range req.Header() {
		for _, v := range values {
			stream.RequestHeader().Add(k, v)
		}
	}
	if err := produce(func(v any) error {
		b, err := json.Marshal(v)
		if err != nil {
			return err
		}
		msg := dynamicpb.NewMessage(req.Msg.Descriptor())
		if err := decodeRequest(b, msg); err != nil {
			return errors.New("invalid upload frame")
		}
		return stream.Send(msg)
	}); err != nil && !errors.Is(err, io.EOF) {
		return rpcError(ctx, err)
	}
	response, err := stream.CloseAndReceive()
	if err != nil {
		return rpcError(ctx, err)
	}
	b, err := json.Marshal(resourceJSON(response.Msg.ProtoReflect()))
	if err != nil {
		return err
	}
	return json.Unmarshal(b, out)
}
