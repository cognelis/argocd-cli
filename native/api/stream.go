package api

import (
	"context"
	"encoding/json"
	"errors"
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
	client, req, err := c.rpcRequest(protocol, method, token, in, true)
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
