package api

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

// OIDC uses the issuer and CLI client ID advertised by Argo CD, including bundled Dex.
type OIDC struct {
	config   oauth2.Config
	provider *oidc.Provider
	client   *http.Client
	external *http.Transport
	codeFlow bool
	claims   json.RawMessage
}

type issuerTransport struct {
	server          url.URL
	local, external http.RoundTripper
}

func safeOIDCURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
		return false
	}
	return u.Scheme == "https" || (u.Scheme == "http" && (u.Hostname() == "localhost" || net.ParseIP(u.Hostname()).IsLoopback()))
}

func (t issuerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if !safeOIDCURL(r.URL.String()) {
		return nil, errors.New("invalid OIDC endpoint")
	}
	if r.URL.Scheme == t.server.Scheme && strings.EqualFold(r.URL.Host, t.server.Host) {
		return t.local.RoundTrip(r)
	}
	return t.external.RoundTrip(r)
}

func (c *Client) OIDC(ctx context.Context, previousIssuer string) (*OIDC, error) {
	var settings struct {
		URL        string
		OIDCConfig struct {
			Issuer, CLIClientID, ClientID string
			Scopes                        []string
			IDTokenClaims                 map[string]json.RawMessage
		}
		DexConfig struct{ Connectors []json.RawMessage }
	}
	if _, err := c.Version(ctx, ""); err != nil {
		return nil, err
	}
	if err := c.Invoke(ctx, "/cluster.SettingsService/Get", "", nil, &settings); err != nil {
		return nil, err
	}
	info := settings.OIDCConfig
	issuer, id, scopes := info.Issuer, info.CLIClientID, info.Scopes
	if len(scopes) == 0 {
		scopes = []string{"openid", "profile", "email", "groups"}
	}
	if id == "" {
		id = info.ClientID
	}
	if issuer == "" && len(settings.DexConfig.Connectors) > 0 {
		issuer = strings.TrimRight(settings.URL, "/") + "/api/dex"
		id = "argo-cd-cli"
		scopes = append(scopes, "federated:id")
	}
	if id == "" || !safeOIDCURL(issuer) {
		return nil, errors.New("Argo CD has no valid OIDC provider configured")
	}
	if previousIssuer != "" && previousIssuer != issuer {
		return nil, errors.New("OIDC issuer changed; sign in again")
	}
	// Use the profile CA for discovery. Never offer the Argo CD client certificate or its TLS bypass to another host.
	external := c.http.Transport.(*http.Transport).Clone()
	if external.TLSClientConfig == nil {
		external.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	}
	if c.stopForward != nil {
		defaults := http.DefaultTransport.(*http.Transport)
		external.Proxy = defaults.Proxy
		external.DialContext = defaults.DialContext
	}
	external.TLSClientConfig.InsecureSkipVerify = false
	external.TLSClientConfig.Certificates = nil
	client := &http.Client{Transport: issuerTransport{c.base, c.http.Transport, external}, CheckRedirect: c.http.CheckRedirect}
	provider, err := oidc.NewProvider(oidc.ClientContext(ctx, client), issuer)
	if err != nil {
		external.CloseIdleConnections()
		return nil, errors.New("OIDC discovery failed")
	}
	var supported struct {
		Scopes []string `json:"scopes_supported"`
		Types  []string `json:"response_types_supported"`
	}
	if err := provider.Claims(&supported); err != nil {
		external.CloseIdleConnections()
		return nil, errors.New("invalid OIDC discovery metadata")
	}
	if len(supported.Scopes) == 0 || slices.Contains(supported.Scopes, oidc.ScopeOfflineAccess) {
		if !slices.Contains(scopes, oidc.ScopeOfflineAccess) {
			scopes = append(scopes, oidc.ScopeOfflineAccess)
		}
	}
	endpoint := provider.Endpoint()
	if !safeOIDCURL(endpoint.AuthURL) || (endpoint.TokenURL != "" && !safeOIDCURL(endpoint.TokenURL)) {
		external.CloseIdleConnections()
		return nil, errors.New("invalid OIDC authorization or token endpoint")
	}
	session := &OIDC{provider: provider, client: client, external: external, codeFlow: slices.Contains(supported.Types, "code"), config: oauth2.Config{ClientID: id, Scopes: scopes, Endpoint: endpoint}}
	if len(info.IDTokenClaims) > 0 {
		session.claims, _ = json.Marshal(map[string]any{"id_token": info.IDTokenClaims})
	}
	return session, nil
}

func (o *OIDC) Close() { o.external.CloseIdleConnections() }

func (o *OIDC) AuthorizationURL(redirect, state, nonce, verifier string) string {
	o.config.RedirectURL = redirect
	opts := []oauth2.AuthCodeOption{oauth2.AccessTypeOffline, oidc.Nonce(nonce)}
	if len(o.claims) > 0 {
		opts = append(opts, oauth2.SetAuthURLParam("claims", string(o.claims)))
	}
	if o.codeFlow {
		opts = append(opts, oauth2.S256ChallengeOption(verifier))
	} else {
		opts = append(opts, oauth2.SetAuthURLParam("response_type", "id_token"))
	}
	return o.config.AuthCodeURL(state, opts...)
}

func (o *OIDC) verify(ctx context.Context, raw, nonce, previousSubject string) (string, error) {
	if raw == "" {
		return "", errors.New("OIDC response missing ID token")
	}
	token, err := o.provider.VerifierContext(ctx, &oidc.Config{ClientID: o.config.ClientID}).Verify(ctx, raw)
	if err != nil || token.Subject == "" || (nonce != "" && token.Nonce != nonce) || (previousSubject != "" && token.Subject != previousSubject) {
		return "", errors.New("invalid OIDC identity token")
	}
	return raw, nil
}

func (o *OIDC) Complete(ctx context.Context, code, raw, verifier, nonce string) (string, string, error) {
	ctx = oidc.ClientContext(ctx, o.client)
	var refresh string
	if o.codeFlow {
		if code == "" {
			return "", "", errors.New("OIDC callback missing authorization code")
		}
		token, err := o.config.Exchange(ctx, code, oauth2.VerifierOption(verifier))
		if err != nil {
			return "", "", errors.New("OIDC authorization code exchange failed")
		}
		raw, _ = token.Extra("id_token").(string)
		refresh = token.RefreshToken
	}
	id, err := o.verify(ctx, raw, nonce, "")
	return id, refresh, err
}

func (o *OIDC) Refresh(ctx context.Context, refresh, subject string) (string, string, error) {
	ctx = oidc.ClientContext(ctx, o.client)
	token, err := o.config.TokenSource(ctx, &oauth2.Token{RefreshToken: refresh}).Token()
	if err != nil {
		return "", "", errors.New("OIDC refresh failed; sign in again")
	}
	raw, _ := token.Extra("id_token").(string)
	id, err := o.verify(ctx, raw, "", subject)
	return id, token.RefreshToken, err
}
