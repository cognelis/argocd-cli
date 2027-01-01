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

	"github.com/spf13/cobra"
	"golang.org/x/term"
)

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

const maxCredentialBytes = 64 << 10

func productCredential(input io.Reader) (string, error) {
	// Allow CRLF and one extra byte to distinguish oversized input.
	b, err := io.ReadAll(io.LimitReader(input, maxCredentialBytes+3))
	if err != nil {
		return "", err
	}
	value := strings.TrimSuffix(strings.TrimSuffix(string(b), "\n"), "\r")
	if len(value) > maxCredentialBytes || value == "" || strings.ContainsAny(value, "\r\n\x00") {
		return "", productUsage("provide one credential of at most 64 KiB")
	}
	return value, nil
}

func productToken(input io.Reader) (string, error) {
	token, err := productCredential(input)
	if err != nil {
		return "", err
	}
	if strings.ContainsAny(token, " \t") {
		return "", productUsage("invalid token input")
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
			return productUsage("pipe the token to --token-stdin or omit the flag for a hidden prompt")
		}
		if !interactive && (profile == "" || address == "" || !stdin) {
			return productUsage("supply --profile NAME, --url URL and --token-stdin")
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
			return productUsage(err.Error())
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
			if err := prompt("Install Skill [both] (agents/codex/claude/both/none or skills targets name): ", &target); err != nil {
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
		output, _ := cmd.Flags().GetString("out-file")
		if target != "none" && output != "" {
			if _, err := productSkillState(target, "", false, output); err != nil {
				return err
			}
		}
		previous, exists := st.Profiles[profile]
		replace, _ := cmd.Flags().GetBool("replace")
		if exists && !replace {
			return productUsage("profile exists; use --replace to verify and update it")
		}
		var ref *productRef
		if exists {
			ref = &previous
		}
		for {
			var input io.Reader = reader
			if !stdin {
				secret, err := readHidden(os.Stdin, cmd.ErrOrStderr(), "API token: ")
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
			checked, _, err := productValidate(ctx, cfg, false)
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
			if _, err := productSkillState(target, "", true, output); err != nil {
				return fmt.Errorf("profile saved; retry skills install --target %s: %w", target, err)
			}
		}
		return productOutput(cmd, map[string]string{"current": profile, "context": profile, "language": lang, "skillTarget": target})
	})
	cmd.Flags().StringVar(&address, "url", "", "Argo CD HTTPS server URL")
	cmd.Flags().BoolVar(&stdin, "token-stdin", false, "Read an API token from standard input")
	cmd.Flags().StringVar(&lang, "language", "", "Completion language (en or zh)")
	cmd.Flags().StringVar(&target, "skill-target", "", "Install Skill for agents, codex, claude, both, none or a name from skills targets")
	cmd.Flags().Bool("replace", false, "Verify and replace an existing profile")
	return cmd
}
