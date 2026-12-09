// Package api talks to the Argo CD REST gateway without using its CLI or its Go SDK.
package api

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
)

// Server fields match the server entry in an Argo CD profile.
type Server struct {
	GRPCWeb    bool   `json:"grpc-web"`
	Address    string `json:"server"`
	RootPath   string `json:"grpc-web-root-path"`
	Plaintext  bool   `json:"plain-text"`
	Insecure   bool   `json:"insecure"`
	CA         string `json:"certificate-authority-data"`
	ClientCert string `json:"client-certificate-data"`
	ClientKey  string `json:"client-certificate-key-data"`
}

type Client struct {
	closeLocal func()
	// OnRPCConnected is optional and receives only the negotiated protocol name.
	OnRPCConnected func(string)
	headers        http.Header
	protocol       atomic.Pointer[string]
	base           url.URL
	http           *http.Client
	h2c            *http.Client
	verifiedTLS    bool
	stopForward    func()
}

func New(server Server) (*Client, error) {
	return NewWithHeaders(server, nil, 0)
}

func NewWithHeaders(server Server, headers http.Header, retries int) (*Client, error) {
	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: server.Insecure} // The profile explicitly controls TLS verification.
	if server.CA != "" {
		ca, err := base64.StdEncoding.DecodeString(server.CA)
		if err != nil {
			return nil, errors.New("invalid profile CA encoding")
		}
		pool, err := x509.SystemCertPool()
		if err != nil {
			return nil, err
		}
		if !pool.AppendCertsFromPEM(ca) {
			return nil, errors.New("invalid profile CA certificate")
		}
		tlsConfig.RootCAs = pool
	}
	if server.ClientCert != "" || server.ClientKey != "" {
		cert, err := base64.StdEncoding.DecodeString(server.ClientCert)
		if err != nil {
			return nil, errors.New("invalid client certificate encoding")
		}
		key, err := base64.StdEncoding.DecodeString(server.ClientKey)
		if err != nil {
			return nil, errors.New("invalid client key encoding")
		}
		pair, err := tls.X509KeyPair(cert, key)
		if err != nil {
			return nil, errors.New("invalid client certificate and key pair")
		}
		tlsConfig.Certificates = []tls.Certificate{pair}
	}
	c, err := NewGateway(server.Address, server.RootPath, server.Plaintext, tlsConfig, headers, retries)
	if err == nil && server.GRPCWeb {
		c.UseRPC(true)
	}
	return c, err
}

// UseRPC applies an explicitly selected or already negotiated transport.
func (c *Client) UseRPC(web bool) {
	protocol := "grpc"
	if web {
		protocol = "grpc-web"
	}
	c.protocol.Store(&protocol)
}

// NewGateway uses the profile's resolved TLS configuration, including mutual TLS.
func NewGateway(address, root string, plaintext bool, tlsConfig *tls.Config, headers http.Header, retries int) (*Client, error) {
	base, err := url.Parse("https://" + address)
	if err != nil || base.Hostname() == "" || base.Host != address || base.User != nil || base.ForceQuery {
		return nil, errors.New("invalid Argo CD server address")
	}
	if plaintext {
		base.Scheme = "http"
	}
	base.Path = strings.TrimRight(root, "/")
	transport := HTTPTransport(tlsConfig, retries)
	c := &Client{headers: headers.Clone(), base: *base, verifiedTLS: !plaintext && (tlsConfig == nil || !tlsConfig.InsecureSkipVerify), http: &http.Client{
		Transport:     transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
	if plaintext {
		transport := transport.Clone()
		transport.Protocols = new(http.Protocols)
		transport.Protocols.SetUnencryptedHTTP2(true)
		c.h2c = &http.Client{Transport: transport, CheckRedirect: c.http.CheckRedirect}
	}
	return c, nil
}

// Address is the configured API endpoint, without credentials or query parameters.
func (c *Client) Address() string {
	base := c.base
	if base.Scheme == "https" && base.Port() == "443" {
		base.Host = strings.TrimSuffix(base.Host, ":443")
	}
	return base.String()
}

// ForwardTo sends server connections down a Kubernetes tunnel while retaining the TLS identity and HTTP authority.
func (c *Client) ForwardTo(address string, stop func()) {
	for _, client := range []*http.Client{c.http, c.h2c} {
		if client == nil {
			continue
		}
		tr := client.Transport.(*http.Transport)
		dial := tr.DialContext
		tr.Proxy = nil
		tr.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) { return dial(ctx, network, address) }
	}
	c.stopForward = stop
}

// OnClose releases resources owned by the configured local server.
func (c *Client) OnClose(close func()) { c.closeLocal = close }

func (c *Client) Close() {
	if c.closeLocal != nil {
		defer c.closeLocal()
	}
	if c.stopForward != nil {
		defer c.stopForward()
	}
	c.http.CloseIdleConnections()
	if c.h2c != nil {
		c.h2c.CloseIdleConnections()
	}
}

var ErrNoGateway = errors.New("server does not expose the Argo CD REST gateway")

// A request to a fixed discovery endpoint can distinguish a missing REST gateway
// from an authentication failure. Resource-level 404s are ordinary API errors.
func (c *Client) request(ctx context.Context, method, path, token string, query url.Values, body, result any, discover bool) error {
	var data []byte
	var err error
	if body != nil {
		data, err = json.Marshal(body)
		if err != nil {
			return err
		}
	}
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(data)
	}
	resp, err := c.send(ctx, method, path, token, query, reader, discover)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if result == nil || resp.StatusCode == http.StatusNoContent {
		return nil
	}
	dec := json.NewDecoder(resp.Body)
	dec.UseNumber()
	if err := dec.Decode(result); err != nil {
		return fmt.Errorf("invalid Argo CD JSON response: %w", err)
	}
	if err := dec.Decode(new(json.RawMessage)); err != io.EOF {
		return errors.New("unexpected trailing Argo CD response data")
	}
	return nil
}

// discover is true only on known, read-only routes. Resource 404s and failed mutations are final.
func (c *Client) call(ctx context.Context, rpc, method, path, token string, query url.Values, body, result any, discover bool) error {
	if c.protocol.Load() == nil {
		restBody := body
		if method == http.MethodGet || method == http.MethodDelete {
			restBody = nil
		}
		err := c.request(ctx, method, path, token, query, restBody, result, discover)
		if !errors.Is(err, ErrNoGateway) {
			return err
		}
		protocol, err := c.RPCProtocol(ctx, token)
		if err != nil {
			return err
		}
		c.protocol.Store(&protocol)
	}
	return c.rpc(ctx, *c.protocol.Load(), rpc, token, body, result)
}

func (c *Client) send(ctx context.Context, method, path, token string, query url.Values, body io.Reader, discover bool) (*http.Response, error) {
	u := c.base
	u.RawPath = u.EscapedPath() + path
	var err error
	u.Path, err = url.PathUnescape(u.RawPath)
	if err != nil {
		return nil, err
	}
	u.RawQuery = query.Encode()
	req, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err != nil {
		return nil, err
	}
	for key, vs := range c.headers {
		for _, v := range vs {
			req.Header.Add(key, v)
		}
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}

	media, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if discover && (resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusMethodNotAllowed || resp.StatusCode == http.StatusUnsupportedMediaType || resp.StatusCode == http.StatusNotImplemented ||
		(resp.StatusCode == http.StatusOK && (media == "text/html" || strings.HasPrefix(media, "application/grpc")))) {
		resp.Body.Close()
		return nil, ErrNoGateway
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		// Server error bodies can echo credentials, particularly on the login endpoint.
		var gateway struct{ Code int }
		_ = json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&gateway)
		resp.Body.Close()
		return nil, HTTPError{Status: resp.StatusCode, GRPCCode: gateway.Code}
	}
	return resp, nil
}

// Logout revokes the session at the configured server without following redirects to the identity provider.
func (c *Client) Logout(ctx context.Context, token string) error {
	u := c.base
	u.Path += "/auth/logout"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), nil)
	if err != nil {
		return err
	}
	cookie := &http.Cookie{Name: "argocd.token", Value: token}
	if err := cookie.Valid(); err != nil {
		return errors.New("invalid session cookie")
	}
	req.Header = c.headers.Clone()
	if req.Header == nil {
		req.Header = make(http.Header)
	}
	req.AddCookie(cookie)
	res, err := c.http.Do(req)
	if err != nil {
		return errors.New("could not reach the server logout endpoint")
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK && res.StatusCode != http.StatusSeeOther {
		return fmt.Errorf("logout returned HTTP %d", res.StatusCode)
	}
	return nil
}
