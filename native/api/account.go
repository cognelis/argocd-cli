package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
)

type Account struct {
	Name         string         `json:"name,omitempty"`
	Enabled      bool           `json:"enabled,omitempty"`
	Capabilities []string       `json:"capabilities,omitempty"`
	Tokens       []AccountToken `json:"tokens,omitempty"`
}

type AccountToken struct {
	ID        string      `json:"id,omitempty"`
	IssuedAt  json.Number `json:"issuedAt,omitempty"`
	ExpiresAt json.Number `json:"expiresAt,omitempty"`
}

func apiPath(parts ...string) (string, error) {
	for i, part := range parts {
		if part == "" || part == "." || part == ".." {
			return "", errors.New("invalid empty or relative API path segment")
		}
		parts[i] = url.PathEscape(part)
	}
	return "/api/v1/" + strings.Join(parts, "/"), nil
}

func (c *Client) Version(ctx context.Context, token string) (map[string]string, error) {
	var v map[string]string
	err := c.call(ctx, "version.VersionService.Version", http.MethodGet, "/api/version", token, nil, nil, &v, true)
	if err == nil && v["Version"] == "" {
		err = errors.New("Argo CD server version missing from response")
	}
	return v, err
}

func (c *Client) Accounts(ctx context.Context, token string) ([]Account, error) {
	var list struct {
		Items []Account `json:"items"`
	}
	err := c.call(ctx, "account.AccountService.ListAccounts", http.MethodGet, "/api/v1/account", token, nil, nil, &list, false)
	if list.Items == nil {
		list.Items = []Account{}
	}
	return list.Items, err
}

func (c *Client) Account(ctx context.Context, token, name string) (Account, error) {
	var acc Account
	path, err := apiPath("account", name)
	if err != nil {
		return acc, err
	}
	err = c.call(ctx, "account.AccountService.GetAccount", http.MethodGet, path, token, nil, map[string]string{"name": name}, &acc, false)
	return acc, err
}

func (c *Client) CanI(ctx context.Context, token, action, resource, subresource string) (string, error) {
	parts := append([]string{"account", "can-i", resource, action}, strings.Split(subresource, "/")...)
	path, err := apiPath(parts...)
	if err != nil {
		return "", err
	}
	var permission struct {
		Value string `json:"value"`
	}
	err = c.call(ctx, "account.AccountService.CanI", http.MethodGet, path, token, nil, map[string]string{"action": action, "resource": resource, "subresource": subresource}, &permission, false)
	return permission.Value, err
}

func (c *Client) CreateAccountToken(ctx context.Context, token, name, id string, seconds int64) (string, error) {
	path, err := apiPath("account", name, "token")
	if err != nil {
		return "", err
	}
	var reply struct{ Token string }
	body := map[string]any{"name": name, "expiresIn": seconds, "id": id}
	if err := c.call(ctx, "account.AccountService.CreateToken", http.MethodPost, path, token, nil, body, &reply, false); err != nil {
		return "", err
	}
	if reply.Token == "" {
		return "", errors.New("Argo CD returned an empty account token")
	}
	return reply.Token, nil
}

func (c *Client) DeleteAccountToken(ctx context.Context, token, name, id string) error {
	path, err := apiPath("account", name, "token", id)
	if err != nil {
		return err
	}
	return c.call(ctx, "account.AccountService.DeleteToken", http.MethodDelete, path, token, nil, map[string]string{"name": name, "id": id}, nil, false)
}
