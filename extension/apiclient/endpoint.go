package apiclient

import "github.com/cognelis/argocd-cli/native/api"

// ProductEndpoint hands off the server selected by core mode, port forwarding or OIDC.
func ProductEndpoint(resolved Client) (*api.Client, string, error) {
	c := resolved.(*client)
	if c.gateway != nil {
		return c.gateway, c.AuthToken, nil
	}
	config, err := c.tlsConfig()
	if err != nil {
		return nil, "", err
	}
	headers, err := parseHeaders(c.Headers)
	if err != nil {
		return nil, "", err
	}
	headers.Set("User-Agent", c.UserAgent)
	endpoint, err := api.NewGateway(c.ServerAddr, c.GRPCWebRootPath, c.PlainText, config, headers, c.httpRetries)
	if err != nil {
		return nil, "", err
	}
	endpoint.UseRPC(c.GRPCWeb)
	return endpoint, c.AuthToken, nil
}
