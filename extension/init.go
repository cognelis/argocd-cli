package commands

import (
	"context"
	"errors"

	"github.com/cognelis/argocd-cli/native/api"

	argocdclient "github.com/argoproj/argo-cd/v3/pkg/apiclient"
	session "github.com/argoproj/argo-cd/v3/pkg/apiclient/session"
	"github.com/argoproj/argo-cd/v3/util/localconfig"
	"sigs.k8s.io/yaml"
)

func productGRPCSession(ctx context.Context, cfg productNative, exchange bool) (productNative, *api.Identity, error) {
	var native localconfig.LocalConfig
	b, err := yaml.Marshal(cfg)
	if err != nil {
		return cfg, nil, err
	}
	if err := yaml.Unmarshal(b, &native); err != nil {
		return cfg, nil, err
	}
	opts := &argocdclient.ClientOptions{InMemoryConfig: &native, RequestContext: ctx, DisableRedirects: cfg.Login != nil}
	if exchange {
		binding, err := native.ResolveContext(native.CurrentContext)
		if err != nil {
			return cfg, nil, err
		}
		if binding.Server.Insecure || binding.Server.PlainText || binding.Server.Core {
			return cfg, nil, errors.New("password storage requires a verified HTTPS server")
		}
		opts.ServerAddr = binding.Server.Server
		native.RemoveToken(binding.User.Name)
		client, err := argocdclient.NewClient(opts)
		if err != nil {
			return cfg, nil, err
		}
		conn, sessions, err := client.NewSessionClient()
		if err != nil {
			return cfg, nil, err
		}
		res, err := sessions.Create(ctx, &session.SessionCreateRequest{Username: cfg.Login.Username, Password: cfg.Login.Password})
		conn.Close()
		if err != nil || res.GetToken() == "" {
			return cfg, nil, errors.New("password authentication failed; check the server connection and the account credentials")
		}
		native.UpsertUser(localconfig.User{Name: binding.User.Name, AuthToken: res.GetToken()})
	}
	client, err := argocdclient.NewClient(opts)
	if err != nil {
		return cfg, nil, err
	}
	conn, sessions, err := client.NewSessionClient()
	if err != nil {
		return cfg, nil, err
	}
	defer conn.Close()
	identity, err := sessions.GetUserInfo(ctx, &session.GetUserInfoRequest{})
	if err != nil {
		return cfg, nil, err
	}
	if !identity.GetLoggedIn() {
		return cfg, nil, errors.New("server returned an anonymous identity")
	}
	if cfg.Login != nil && identity.GetUsername() != cfg.Login.Username {
		return cfg, nil, errors.New("server returned an unexpected identity for the saved login")
	}
	b, err = yaml.Marshal(native)
	if err != nil {
		return cfg, nil, err
	}
	cfg = productNative{Login: cfg.Login}
	err = yaml.Unmarshal(b, &cfg)
	return cfg, &api.Identity{LoggedIn: identity.LoggedIn, Username: identity.Username, Issuer: identity.Iss, Groups: identity.Groups}, err
}
