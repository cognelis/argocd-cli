package api

import (
	"context"
	"errors"
	"net/http"
)

type Identity struct {
	LoggedIn bool     `json:"loggedIn,omitempty"`
	Username string   `json:"username,omitempty"`
	Issuer   string   `json:"iss,omitempty"`
	Groups   []string `json:"groups,omitempty"`
}

func (c *Client) UserInfo(ctx context.Context, token string) (*Identity, error) {
	var id Identity
	err := c.call(ctx, "session.SessionService.GetUserInfo", http.MethodGet, "/api/v1/session/userinfo", token, nil, nil, &id, true)
	if err != nil {
		return nil, err
	}
	return &id, nil
}

func (c *Client) Login(ctx context.Context, username, password string) (string, error) {
	if !c.verifiedTLS {
		return "", errors.New("password storage requires a verified HTTPS server")
	}
	return c.CreateSession(ctx, username, password)
}

// CreateSession exchanges credentials using the transport explicitly selected for a one-time login.
func (c *Client) CreateSession(ctx context.Context, username, password string) (string, error) {
	// Only the read-only probe can select a different transport. Never submit a password twice.
	var version struct{ Version string }
	if err := c.call(ctx, "version.VersionService.Version", http.MethodGet, "/api/version", "", nil, nil, &version, true); err != nil {
		return "", err
	}
	if version.Version == "" {
		return "", errors.New("Argo CD server version missing from response")
	}
	var session struct {
		Token string `json:"token"`
	}
	body := struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}{username, password}
	if err := c.call(ctx, "session.SessionService.Create", http.MethodPost, "/api/v1/session", "", nil, body, &session, false); err != nil {
		return "", err
	}
	if session.Token == "" {
		return "", errors.New("Argo CD server returned an empty session token")
	}
	return session.Token, nil
}
