package api

import (
	"context"
	"crypto/tls"
	"net"
	"net/http"
	"time"
)

// Retry only failed connection attempts. Once HTTP can send a request, a write must not be replayed.
func HTTPTransport(config *tls.Config, retries int) *http.Transport {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.TLSClientConfig = config
	if retries <= 0 {
		return tr
	}
	dial := tr.DialContext
	tr.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		for attempt := 0; ; attempt++ {
			conn, err := dial(ctx, network, address)
			if err == nil || attempt >= retries {
				return conn, err
			}
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(time.Second):
			}
		}
	}
	return tr
}
