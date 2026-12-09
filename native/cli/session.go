package commands

import (
	"context"
	"errors"

	"github.com/cognelis/argocd-cli/native/api"
)

func profileEndpoint(server map[string]any) (*api.Client, error) {
	endpoint, err := decodeEndpoint(server)
	if err != nil {
		return nil, err
	}
	return api.New(endpoint)
}

func productValidate(ctx context.Context, cfg productNative, exchange bool) (productNative, *api.Identity, error) {
	selected, err := cfg.selected(cfg.Current)
	if err != nil {
		return cfg, nil, err
	}
	server, user := selected.Servers[0], selected.Users[0]
	refresh, _ := user["refresh-token"].(string)
	if server["core"] == true {
		return productGRPCSession(ctx, cfg, exchange)
	}
	client, err := profileEndpoint(server)
	if err != nil {
		return cfg, nil, err
	}
	defer client.Close()
	token, _ := user["auth-token"].(string)
	if exchange && cfg.Login != nil {
		token, err = client.Login(ctx, cfg.Login.Username, cfg.Login.Password)
		if err != nil {
			return cfg, nil, err
		}
	}
	if cfg.Login == nil && refresh != "" && productSessionDue(token) {
		var claims struct{ Iss, Sub string }
		if !readTokenClaims(token, &claims) || claims.Iss == "" || claims.Sub == "" {
			return cfg, nil, errors.New("invalid previous OIDC identity; sign in again")
		}
		provider, err := client.OIDC(ctx, claims.Iss)
		if err != nil {
			return cfg, nil, err
		}
		defer provider.Close()
		var replacement string
		token, replacement, err = provider.Refresh(ctx, refresh, claims.Sub)
		if err != nil {
			return cfg, nil, err
		}
		user["auth-token"] = token
		if replacement != "" {
			user["refresh-token"] = replacement
		}
	}
	id, err := client.UserInfo(ctx, token)
	if err != nil {
		if exchange && errors.Is(err, api.ErrNoGateway) {
			return cfg, nil, errors.New("session issued but identity endpoint unavailable")
		}
		return cfg, nil, err
	}
	if !id.LoggedIn {
		return cfg, nil, errors.New("server returned an anonymous identity")
	}
	if cfg.Login != nil && id.Username != cfg.Login.Username {
		return cfg, nil, errors.New("server returned an unexpected identity for the saved login")
	}
	if exchange && cfg.Login != nil {
		user["auth-token"] = token
		delete(user, "refresh-token")
	}
	return cfg, id, nil
}
