package grpcclient

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"sync"

	"github.com/cognelis/argocd-cli/native/api"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

type restStream struct {
	ctx           context.Context
	cancel        context.CancelFunc
	api           *api.Client
	method, token string
	ready         chan struct{}
	once          sync.Once
	upload        *io.PipeWriter
	request       *io.PipeReader
	response      *http.Response
	decoder       *json.Decoder
	err           error
	stop          func() bool
}

func newRESTStream(ctx, lifetime context.Context, c *api.Client, method, token string, desc *grpc.StreamDesc) *restStream {
	ctx, cancel := context.WithCancel(ctx)
	s := &restStream{ctx: ctx, cancel: cancel, api: c, method: method, token: token, ready: make(chan struct{})}
	s.stop = context.AfterFunc(lifetime, cancel)
	if desc.ClientStreams {
		s.request, s.upload = io.Pipe()
		s.start(nil, s.request)
	}
	return s
}

func (s *restStream) start(in any, body io.Reader) {
	s.once.Do(func() {
		go func() {
			s.response, s.err = s.api.StreamREST(s.ctx, s.method, s.token, in, body)
			if s.request != nil {
				_ = s.request.CloseWithError(s.err)
			}
			if s.err == nil {
				s.decoder = json.NewDecoder(s.response.Body)
			}
			close(s.ready)
			if s.err != nil {
				s.finish()
			}
		}()
	})
}

func (s *restStream) finish()                  { s.stop(); s.cancel() }
func (s *restStream) Context() context.Context { return s.ctx }
func (s *restStream) SendMsg(v any) error {
	if s.upload != nil {
		return json.NewEncoder(s.upload).Encode(v)
	}
	// Marshal before handing the immutable request to the HTTP goroutine.
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	s.start(json.RawMessage(b), nil)
	return nil
}
func (s *restStream) CloseSend() error {
	if s.upload != nil {
		return s.upload.Close()
	}
	return nil
}
func (s *restStream) wait() error {
	select {
	case <-s.ready:
		return gatewayError(s.err)
	case <-s.ctx.Done():
		select {
		case <-s.ready:
			return gatewayError(s.err)
		default:
			return status.FromContextError(s.ctx.Err()).Err()
		}
	}
}
func (s *restStream) Header() (metadata.MD, error) {
	if err := s.wait(); err != nil {
		return nil, err
	}
	return toMetadata(s.response.Header), nil
}
func (s *restStream) Trailer() metadata.MD {
	select {
	case <-s.ready:
		if s.response != nil {
			return toMetadata(s.response.Trailer)
		}
	default:
	}
	return nil
}

func (s *restStream) RecvMsg(v any) error {
	if err := s.wait(); err != nil {
		return err
	}
	var err error
	if s.upload != nil {
		err = s.decoder.Decode(v)
	} else {
		var data json.RawMessage
		data, err = api.NextEvent(s.decoder)
		if err == nil {
			err = json.Unmarshal(data, v)
		} else {
			err = webError(err)
		}
	}
	if err != nil || s.upload != nil {
		_ = s.response.Body.Close()
		s.finish()
	}
	return err
}
