package api

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
)

type HTTPError struct{ Status, GRPCCode int }

func (e HTTPError) Error() string {
	return fmt.Sprintf("Argo CD API returned HTTP %d (%s)", e.Status, http.StatusText(e.Status))
}

// ErrUseRPC is returned only before sending anything to the gateway.
var ErrUseRPC = errors.New("operation requires the RPC transport")

//go:embed routes.json
var routeData []byte

type binding struct {
	Method       string
	Path         string
	Body         string
	Query        []string
	ClientStream bool
	ServerStream bool
}

var routes = sync.OnceValues(func() (map[string][]binding, error) {
	var m map[string][]binding
	err := json.Unmarshal(routeData, &m)
	return m, err
})

func (c *Client) ProbeREST(ctx context.Context, token string) error {
	var v struct{ Version string }
	if err := c.request(ctx, http.MethodGet, "/api/version", token, nil, nil, &v, true); err != nil {
		return err
	}
	if v.Version == "" {
		return ErrNoGateway
	}
	return nil
}

func field(m map[string]any, path string) any {
	var v any = m
	for _, part := range strings.Split(path, ".") {
		obj, _ := v.(map[string]any)
		v = obj[part]
	}
	return v
}

func bindPath(template string, m map[string]any) (string, bool) {
	parts := strings.Split(template, "/")
	for i, part := range parts {
		if !strings.HasPrefix(part, "{") {
			continue
		}
		key := strings.TrimSuffix(strings.TrimPrefix(part, "{"), "}")
		key, wildcard := strings.CutSuffix(key, "=**")
		var s string
		switch v := field(m, key).(type) {
		case string:
			s = v
		case json.Number:
			if _, err := v.Int64(); err != nil {
				return "", false
			}
			s = v.String()
		}
		if s == "" {
			return "", false
		}
		for _, segment := range strings.Split(s, "/") {
			if segment == "." || segment == ".." {
				return "", false
			}
		}
		values := []string{s}
		if wildcard {
			values = strings.Split(s, "/")
		}
		for j, v := range values {
			if v == "" || v == "." || v == ".." {
				return "", false
			}
			// grpc-gateway treats a literal colon as a method verb. Argo also QueryUnescapes these segments.
			values[j] = strings.ReplaceAll(strings.ReplaceAll(url.PathEscape(v), "+", "%2B"), ":", "%3A")
		}
		parts[i] = strings.Join(values, "/")
	}
	return strings.Join(parts, "/"), true
}

func queryValues(m map[string]any, keys []string) (url.Values, error) {
	q := url.Values{}
	for _, key := range keys {
		v := field(m, key)
		if v == nil {
			continue
		}
		k := strings.ToLower(key)
		if strings.Contains(k, "password") || strings.Contains(k, "token") || strings.Contains(k, "secret") || strings.Contains(k, "privatekey") || k == "gcpserviceaccountkey" || k == "tlsclientcertkey" || k == "proxy" {
			return nil, ErrUseRPC
		}
		values, ok := v.([]any)
		if !ok {
			values = []any{v}
		}
		for _, value := range values {
			switch value.(type) {
			case string, bool, json.Number:
				q.Add(key, fmt.Sprint(value))
			default:
				return nil, ErrUseRPC
			}
		}
	}
	return q, nil
}

func routeFor(method string, in any) (binding, string, url.Values, any, error) {
	table, err := routes()
	if err != nil {
		return binding{}, "", nil, nil, err
	}
	if len(table[method]) == 0 {
		return binding{}, "", nil, nil, ErrUseRPC
	}
	b, err := json.Marshal(in)
	if err != nil {
		return binding{}, "", nil, nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var values map[string]any
	if err := dec.Decode(&values); err != nil {
		return binding{}, "", nil, nil, err
	}
	for _, r := range table[method] {
		// The GET binding cannot encode repeated ResourceDiff messages and would put manifests in proxy logs.
		if method == "/application.ApplicationService/ServerSideDiff" && (values["liveResources"] != nil || values["targetManifests"] != nil) {
			return binding{}, "", nil, nil, ErrUseRPC
		}
		p, ok := bindPath(r.Path, values)
		if !ok {
			continue
		}
		query, err := queryValues(values, r.Query)
		if err != nil {
			return binding{}, "", nil, nil, err
		}
		var body any
		switch r.Body {
		case "":
		case "*":
			body = in
		default:
			body = field(values, r.Body)
			if body == nil {
				return binding{}, "", nil, nil, ErrUseRPC
			}
		}
		return r, p, query, body, nil
	}
	return binding{}, "", nil, nil, ErrUseRPC
}

func (c *Client) InvokeREST(ctx context.Context, method, token string, in, out any) error {
	if c.protocol.Load() != nil {
		return ErrUseRPC
	}
	r, path, query, body, err := routeFor(method, in)
	if err != nil {
		return err
	}
	if r.ClientStream || r.ServerStream {
		return ErrUseRPC
	}
	return c.request(ctx, r.Method, path, token, query, body, out, false)
}

// StreamREST opens the generated gateway route. Upload bodies contain consecutive JSON messages.
func (c *Client) StreamREST(ctx context.Context, method, token string, in any, upload io.Reader) (*http.Response, error) {
	r, path, query, _, err := routeFor(method, in)
	if err != nil {
		return nil, err
	}
	if !r.ClientStream && !r.ServerStream {
		return nil, ErrUseRPC
	}
	return c.send(ctx, r.Method, path, token, query, upload, false)
}
