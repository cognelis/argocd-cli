package commands

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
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
		cfg, err = readUpstreamBinding(path, contextName)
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
	if refresh, _ := user["refresh-token"].(string); server["core"] == true || refresh != "" {
		return nil, errCompatibility
	}
	if server["server"] == nil || server["server"] == "" {
		return nil, errors.New("Argo CD server address unspecified")
	}
	for flag, field := range map[string]string{"grpc-web": "grpc-web", "plaintext": "plain-text", "insecure": "insecure"} {
		if enabled, _ := f.GetBool(flag); enabled {
			server[field] = true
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
	endpoint, err := decodeEndpoint(server)
	if err != nil {
		return nil, err
	}
	client, err := api.NewWithHeaders(endpoint, headers, retries)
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
