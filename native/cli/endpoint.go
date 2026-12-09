package commands

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"k8s.io/client-go/tools/clientcmd"
	"maps"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/cognelis/argocd-cli/native/api"
	"github.com/spf13/cobra"
	"sigs.k8s.io/yaml"
)

type profileAPI struct {
	client *api.Client
	token  string
}

func upstreamConfigPath() string {
	if dir := os.Getenv("ARGOCD_CONFIG_DIR"); dir != "" {
		return filepath.Join(dir, "config")
	}
	home, _ := os.UserHomeDir()
	legacy := filepath.Join(home, ".argocd")
	if _, err := os.Stat(legacy); err == nil {
		return filepath.Join(legacy, "config")
	}
	dir := os.Getenv("XDG_CONFIG_HOME")
	if dir == "" {
		dir = filepath.Join(home, ".config")
	}
	return filepath.Join(dir, "argocd", "config")
}

func readUpstreamBinding(path, contextName string) (productNative, error) {
	var cfg productNative
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return cfg, nil
	}
	if err != nil {
		return cfg, err
	}
	if err := yaml.Unmarshal(raw, &cfg); err != nil {
		return cfg, errors.New("invalid Argo CD config")
	}
	if contextName == "" {
		contextName = cfg.Current
	}
	if contextName == "" && len(cfg.Contexts) == 0 {
		return cfg, nil
	}
	return cfg.selected(contextName)
}

func renewingFileBinding(ctx context.Context, path, contextName string) (productNative, error) {
	cfg, err := readUpstreamBinding(path, contextName)
	if err != nil {
		return cfg, err
	}
	if due, err := cfg.needsSessionRenewal(); !due || err != nil {
		return cfg, err
	}
	lock, err := lockProfileSession(ctx, path)
	if err != nil {
		return cfg, err
	}
	defer lock.Unlock()
	session, err := readLocalSessionFile(path, false)
	if err != nil {
		return cfg, err
	}
	if contextName == "" {
		contextName = session.config.Current
	}
	cfg, err = session.config.selected(contextName)
	if err != nil {
		return cfg, err
	}
	if due, err := cfg.needsSessionRenewal(); !due || err != nil {
		return cfg, err
	}
	cfg, _, err = productValidate(ctx, cfg, cfg.Login != nil)
	if err != nil {
		return cfg, err
	}
	// selected() shares the target user row with the full file; keep all the other contexts.
	return cfg, session.save(session.config)
}

func (s productStore) openProfile(cmd *cobra.Command, name string) (*profileAPI, error) {
	f := cmd.Flags()
	if f.Changed("config") {
		if f.Changed("profile") {
			return nil, errors.New("choose either --profile or --config")
		}
		name = ""
	}
	var cfg productNative
	var err error
	if name == "" {
		path, _ := f.GetString("config")
		contextName, _ := f.GetString("argocd-context")
		if f.Changed("server") || f.Changed("auth-token") {
			cfg, err = readUpstreamBinding(path, contextName)
		} else {
			cfg, err = renewingFileBinding(cmd.Context(), path, contextName)
		}
	} else {
		for _, flag := range []string{"server", "auth-token", "argocd-context"} {
			if f.Changed(flag) {
				return nil, fmt.Errorf("selected profile conflicts with --%s", flag)
			}
		}
		_, cfg, err = s.sessionConfig(cmd.Context(), name)
		if err == nil {
			cfg, err = cfg.selected(cfg.Current)
		}
	}
	if err != nil {
		return nil, err
	}
	if err := applyPromptSetting(cmd, cfg); err != nil {
		return nil, err
	}
	server := map[string]any{}
	user := map[string]any{}
	if len(cfg.Servers) == 1 && len(cfg.Users) == 1 {
		server, user = cfg.Servers[0], cfg.Users[0]
	}
	token, _ := user["auth-token"].(string)
	if name == "" {
		if host, _ := f.GetString("server"); host != "" {
			server["server"] = host
		}
		if value, _ := f.GetString("auth-token"); value != "" {
			token = strings.TrimSpace(value)
		}
	}
	if server["core"] == true {
		return boundCoreEndpoint(cmd, server)
	}
	if server["server"] == nil || server["server"] == "" {
		if forwardingRequested(cmd) {
			server["server"] = "port-forward"
		} else {
			return nil, errors.New("Argo CD server address unspecified")
		}
	}
	client, err := nativeTransport(cmd, server)
	if err != nil {
		return nil, err
	}
	level, _ := f.GetString("loglevel")
	if level == "debug" || level == "trace" {
		format, _ := f.GetString("logformat")
		var once sync.Once
		client.OnRPCConnected = func(protocol string) {
			once.Do(func() {
				msg := "Connected using gRPC"
				if protocol == "grpc-web" {
					msg = "Connected using gRPC-Web"
				}
				if format == "text" {
					fmt.Fprintln(cmd.ErrOrStderr(), msg)
				} else {
					json.NewEncoder(cmd.ErrOrStderr()).Encode(map[string]string{"level": "debug", "msg": msg})
				}
			})
		}
	}
	return &profileAPI{client, token}, nil
}

func nativeServerOptions(cmd *cobra.Command, stored map[string]any) (map[string]any, error) {
	f := cmd.Flags()
	server := maps.Clone(stored)
	if forwardingRequested(cmd) || server["port-forward"] == true || server["server"] == "port-forward" {
		server["port-forward"] = true
		for _, key := range []string{"kube-context", "port-forward-namespace", "server-name"} {
			if value, err := f.GetString(key); err == nil && value != "" && (f.Changed(key) || server[key] == nil) {
				server[key] = value
			}
		}
		cfg := forwardConfig(server)
		if server["kube-context"] == nil {
			raw, err := cfg.RawConfig()
			if err != nil {
				return nil, err
			}
			server["kube-context"] = raw.CurrentContext
		}
		if server["port-forward-namespace"] == nil {
			ns, _, err := cfg.Namespace()
			if err != nil {
				return nil, err
			}
			server["port-forward-namespace"] = ns
		}
	}
	for flag, field := range map[string]string{"grpc-web": "grpc-web", "plaintext": "plain-text", "insecure": "insecure"} {
		if enabled, _ := f.GetBool(flag); enabled || f.Changed(flag) {
			server[field] = enabled
		}
	}
	if path, _ := f.GetString("grpc-web-root-path"); path != "" {
		server["grpc-web-root-path"] = path
	}
	crt, _ := f.GetString("client-crt")
	key, _ := f.GetString("client-crt-key")
	if (crt == "") != (key == "") {
		return nil, errors.New("--client-crt and --client-crt-key must be specified together")
	}
	for flag, field := range map[string]string{"server-crt": "certificate-authority-data", "client-crt": "client-certificate-data", "client-crt-key": "client-certificate-key-data"} {
		if path, _ := f.GetString(flag); path != "" {
			data, err := os.ReadFile(path)
			if err != nil {
				return nil, err
			}
			server[field] = base64.StdEncoding.EncodeToString(data)
		}
	}
	return server, nil
}

func nativeTransport(cmd *cobra.Command, stored map[string]any) (*api.Client, error) {
	server, err := nativeServerOptions(cmd, stored)
	if err != nil {
		return nil, err
	}
	return resolvedTransport(cmd, server)
}

func resolvedTransport(cmd *cobra.Command, server map[string]any) (*api.Client, error) {
	f := cmd.Flags()
	var headers http.Header
	extra, _ := f.GetStringSlice("header")
	if len(extra) > 0 {
		headers = make(http.Header)
	}
	for _, raw := range extra {
		k, v, ok := strings.Cut(raw, ":")
		if !ok || strings.TrimSpace(k) == "" {
			return nil, errors.New("additional headers must be colon-separated")
		}
		headers.Add(k, strings.TrimSpace(v))
	}
	retries, _ := f.GetInt("http-retry-max")
	return openNativeTransport(cmd.Context(), server, headers, retries)
}

func forwardingRequested(c *cobra.Command) bool {
	flag, _ := c.Flags().GetBool("port-forward")
	ns, _ := c.Flags().GetString("port-forward-namespace")
	return flag || ns != ""
}

func forwardConfig(server map[string]any) clientcmd.ClientConfig {
	contextName, _ := server["kube-context"].(string)
	return clientcmd.NewNonInteractiveDeferredLoadingClientConfig(clientcmd.NewDefaultClientConfigLoadingRules(), &clientcmd.ConfigOverrides{CurrentContext: contextName})
}

func openNativeTransport(ctx context.Context, server map[string]any, headers http.Header, retries int) (*api.Client, error) {
	endpoint, err := decodeEndpoint(server)
	if err != nil {
		return nil, err
	}
	if server["port-forward"] != true && endpoint.Address != "port-forward" {
		return api.NewWithHeaders(endpoint, headers, retries)
	}
	config := forwardConfig(server)
	cfg, err := config.ClientConfig()
	if err != nil {
		return nil, err
	}
	ns, _ := server["port-forward-namespace"].(string)
	if ns == "" {
		ns, _, err = config.Namespace()
		if err != nil {
			return nil, err
		}
	}
	name, _ := server["server-name"].(string)
	if name == "" {
		name = "argocd-server"
	}
	if endpoint.Address == "port-forward" || endpoint.Address == "" {
		endpoint.Address = name + "." + ns + ".svc"
	}
	client, err := api.NewWithHeaders(endpoint, headers, retries)
	if err != nil {
		return nil, err
	}
	port, _, stop, err := openKubeForward(ctx, cfg, ns, "127.0.0.1", 0, 8080, "app.kubernetes.io/name="+name)
	if err != nil {
		client.Close()
		return nil, err
	}
	client.ForwardTo(net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), stop)
	return client, nil
}

func decodeEndpoint(server map[string]any) (api.Server, error) {
	var endpoint api.Server
	data, err := json.Marshal(server)
	if err == nil {
		err = json.Unmarshal(data, &endpoint)
	}
	if err != nil {
		return endpoint, errors.New("invalid profile server")
	}
	return endpoint, nil
}
