package commands

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"
	"time"

	argocdclient "github.com/argoproj/argo-cd/v3/pkg/apiclient"
	session "github.com/argoproj/argo-cd/v3/pkg/apiclient/session"
	"github.com/argoproj/argo-cd/v3/util/localconfig"
	"github.com/spf13/cobra"
	"golang.org/x/term"
	"sigs.k8s.io/yaml"
)

// Let the native client refresh this candidate in memory before committing it.
func productValidate(ctx context.Context, cfg productNative) (productNative, *session.GetUserInfoResponse, error) {
	var native localconfig.LocalConfig
	b, err := yaml.Marshal(cfg)
	if err != nil {
		return cfg, nil, err
	}
	if err := yaml.Unmarshal(b, &native); err != nil {
		return cfg, nil, err
	}
	path, read, write := localconfig.ProfilePath, localconfig.ProfileRead, localconfig.ProfileWrite
	defer func() { localconfig.ProfilePath, localconfig.ProfileRead, localconfig.ProfileWrite = path, read, write }()
	localconfig.ProfilePath = "argocd-cli:validation"
	localconfig.ProfileRead = func() (*localconfig.LocalConfig, error) { return &native, nil }
	localconfig.ProfileWrite = func(next localconfig.LocalConfig) error { native = next; return nil }
	client, err := argocdclient.NewClient(&argocdclient.ClientOptions{ConfigPath: localconfig.ProfilePath, RequestContext: ctx})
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
	b, err = yaml.Marshal(native)
	if err != nil {
		return cfg, nil, err
	}
	err = yaml.Unmarshal(b, &cfg)
	return cfg, identity, err
}

func productNewConfig(name, address string) (productNative, error) {
	server, err := url.Parse(address)
	if err != nil || server.Scheme != "https" || server.Hostname() == "" || server.User != nil || server.RawQuery != "" || server.Fragment != "" {
		return productNative{}, productUsage("--url requires an HTTPS server URL")
	}
	return productNative{
		Current:  name,
		Contexts: []map[string]any{{"name": name, "server": server.Host, "user": name}},
		Servers:  []map[string]any{{"server": server.Host, "grpc-web-root-path": strings.TrimSuffix(server.Path, "/")}},
		Users:    []map[string]any{{"name": name}},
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
	var lang, target string
	cmd := productCmd("init", "Configure and verify a new Argo CD profile", 0, func(cmd *cobra.Command, _ []string) error {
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
		if ca, _ := cmd.Flags().GetString("server-crt"); ca != "" {
			b, err := os.ReadFile(ca)
			if err != nil {
				return err
			}
			cfg.Servers[0]["certificate-authority-data"] = base64.StdEncoding.EncodeToString(b)
		}
		st, err := store.state()
		if err != nil {
			return err
		}
		if interactive {
			fmt.Fprintln(cmd.ErrOrStderr(), "Press Enter to accept the value in brackets.")
			if err := prompt("Completion language [ "+st.Language+" ] (en/zh): ", &lang); err != nil {
				return err
			}
			if err := prompt("Install Skill [both] (codex/claude/both/none): ", &target); err != nil {
				return err
			}
		}
		if lang == "" {
			lang = st.Language
		}
		if target == "" {
			target = "both"
		}
		if lang != "en" && lang != "zh" {
			return productUsage("choose language en or zh")
		}
		if _, err := productTargets(target); target != "none" && err != nil {
			return err
		}
		previous, exists := st.Profiles[profile]
		replace, _ := cmd.Flags().GetBool("replace")
		if exists && !replace {
			return errors.New("profile exists; use --replace to verify and update it")
		}
		var ref *productRef
		if exists {
			ref = &previous
		}
		for {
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
			seconds, _ := cmd.Flags().GetInt("timeout-seconds")
			ctx, cancel := context.WithTimeout(cmd.Context(), time.Duration(seconds)*time.Second)
			checked, _, err := productValidate(ctx, cfg)
			cancel()
			if err == nil {
				cfg = checked
				break
			}
			if !interactive {
				return err
			}
			fmt.Fprintln(cmd.ErrOrStderr(), "Verification failed:", err)
			var retry string
			if err := prompt("Retry token? [y/N]: ", &retry); err != nil {
				return err
			}
			if !strings.EqualFold(retry, "y") {
				return errors.New("setup cancelled")
			}
		}
		if err := store.put(profile, cfg, ref, true, lang); err != nil {
			return err
		}
		if target != "none" {
			if _, err := productSkillState(target, true); err != nil {
				return fmt.Errorf("profile saved; retry skills install --target %s: %w", target, err)
			}
		}
		return productOutput(cmd, map[string]string{"current": profile, "context": profile, "language": lang, "skillTarget": target})
	})
	cmd.Flags().StringVar(&address, "url", "", "Argo CD HTTPS server URL")
	cmd.Flags().BoolVar(&stdin, "token-stdin", false, "Read an API token from standard input")
	cmd.Flags().StringVar(&lang, "language", "", "Completion language (en or zh)")
	cmd.Flags().StringVar(&target, "skill-target", "", "Install Skill for codex, claude, both or none")
	cmd.Flags().Bool("replace", false, "Verify and replace an existing profile")
	return cmd
}
