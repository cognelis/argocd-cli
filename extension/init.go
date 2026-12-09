package commands

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"
	"sigs.k8s.io/yaml"
	argocdclient "github.com/argoproj/argo-cd/v3/pkg/apiclient"
	session "github.com/argoproj/argo-cd/v3/pkg/apiclient/session"
)

// Validate the exact saved configuration in isolation. A refresh performed by
// the official client is picked up before the profile is committed.
func productValidate(parent context.Context, cfg productNative, timeout int) (productNative, error) {
	dir, err := os.MkdirTemp("", "argocd-cli-check-")
	if err != nil { return cfg, err }
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "config")
	body, err := yaml.Marshal(cfg)
	if err != nil { return cfg, err }
	if err := os.WriteFile(path, body, 0600); err != nil { return cfg, err }
	opts := argocdclient.ClientOptions{ConfigPath: path}
	client, err := argocdclient.NewClient(&opts)
	if err != nil { return cfg, err }
	conn, sessions, err := client.NewSessionClient()
	if err != nil { return cfg, err }
	defer conn.Close()
	ctx, cancel := context.WithTimeout(parent, time.Duration(timeout)*time.Second)
	defer cancel()
	identity, err := sessions.GetUserInfo(ctx, &session.GetUserInfoRequest{})
	if err != nil { return cfg, err }
	if !identity.GetLoggedIn() { return cfg, errors.New("server returned an anonymous identity") }
	return productRead(path)
}

func productNewConfig(name, address string) (productNative, error) {
	server, err := url.Parse(address)
	if err != nil || server.Scheme != "https" || server.Hostname() == "" || server.User != nil || server.RawQuery != "" || server.Fragment != "" {
		return productNative{}, errors.New("--url requires an HTTPS server URL")
	}
	return productNative{
		Current: name,
		Contexts: []map[string]any{{"name": name, "server": server.Host, "user": name}},
		Servers: []map[string]any{{"server": server.Host, "grpc-web-root-path": strings.TrimSuffix(server.Path, "/")}},
		Users: []map[string]any{{"name": name}},
	}, nil
}

func productToken(input io.Reader) (string, error) {
	b, err := io.ReadAll(io.LimitReader(input, 65537))
	if err != nil {
		return "", err
	}
	token := strings.TrimRight(string(b), "\r\n")
	if len(b) > 65536 || token == "" || strings.ContainsAny(token, " \t\r\n") {
		return "", errors.New("invalid token input")
	}
	return token, nil
}

func productInit(store *productStore, name *string) *cobra.Command {
	var address string
	var stdin bool
	var seconds int
	cmd := productCmd("init", "Configure and verify a new Argo CD profile", 0, func(cmd *cobra.Command, _ []string) error {
		if seconds < 1 || seconds > 600 {
			return errors.New("timeout must be between 1 and 600 seconds")
		}
		profile := *name
		interactive := term.IsTerminal(int(os.Stdin.Fd()))
		if stdin && interactive {
			return errors.New("pipe the token to --token-stdin or omit the flag for a hidden prompt")
		}
		if !interactive && (profile == "" || address == "" || !stdin) {
			return errors.New("supply --profile NAME, --url URL and --token-stdin")
		}
		reader := bufio.NewReader(cmd.InOrStdin())
		prompt := func(label string, value *string) error {
			if *value != "" {
				return nil
			}
			fmt.Fprint(cmd.ErrOrStderr(), label)
			line, err := reader.ReadString('\n')
			*value = strings.TrimSpace(line)
			return err
		}
		if err := prompt("Profile name: ", &profile); err != nil {
			return err
		}
		if _, err := store.profile(profile); err != nil {
			return err
		}
		if err := prompt("Server URL: ", &address); err != nil {
			return err
		}
		cfg, err := productNewConfig(profile, address)
		if err != nil {
			return err
		}
		var input io.Reader = reader
		if !stdin {
			fmt.Fprint(cmd.ErrOrStderr(), "API token: ")
			secret, err := term.ReadPassword(int(os.Stdin.Fd()))
			fmt.Fprintln(cmd.ErrOrStderr())
			if err != nil {
				return err
			}
			input = bytes.NewReader(secret)
		}
		token, err := productToken(input)
		if err != nil {
			return err
		}
		cfg.Users[0]["auth-token"] = token
		cfg, err = productValidate(cmd.Context(), cfg, seconds)
		if err != nil {
			return err
		}
		if err := store.add(profile, cfg); err != nil {
			return err
		}
		if err := store.use(profile); err != nil {
			return fmt.Errorf("profile saved; select it with profile use: %w", err)
		}
		return productOutput(cmd, map[string]string{"current": profile, "context": profile})
	})
	cmd.Flags().StringVar(&address, "url", "", "Argo CD HTTPS server URL")
	cmd.Flags().BoolVar(&stdin, "token-stdin", false, "Read an API token from standard input")
	cmd.Flags().IntVar(&seconds, "timeout-seconds", 30, "Identity request timeout")
	productOutputFlags(cmd)
	return cmd
}
