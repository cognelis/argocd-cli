package commands

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"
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

func productInit(store *productStore, name *string, opts *argocdclient.ClientOptions) *cobra.Command {
	var source string
	var seconds int
	cmd := productCmd("init", "Validate and activate a profile from a saved context", 0, func(cmd *cobra.Command, _ []string) error {
		if seconds < 1 || seconds > 600 { return errors.New("timeout must be between 1 and 600 seconds") }
		cfg, err := productRead(opts.ConfigPath)
		if err != nil { return err }
		profile := *name
		if profile == "" || source == "" {
			stat, err := os.Stdin.Stat()
			if err != nil || stat.Mode()&os.ModeCharDevice == 0 { return errors.New("specify --profile NAME and --context CONTEXT") }
			input := bufio.NewReader(cmd.InOrStdin())
			if source == "" {
				for _, c := range cfg.Contexts { fmt.Fprintln(cmd.ErrOrStderr(), c["name"]) }
				fmt.Fprint(cmd.ErrOrStderr(),"Context: ")
				line,err := input.ReadString('\n')
				if err != nil { return err }
				source = strings.TrimSpace(line)
			}
			if profile == "" {
				fmt.Fprint(cmd.ErrOrStderr(),"Profile name: ")
				line,err := input.ReadString('\n')
				if err != nil { return err }
				profile = strings.TrimSpace(line)
			}
		}
		if _, err := store.profile(profile); err != nil { return err }
		single, err := cfg.selected(source)
		if err != nil { return err }
		single, err = productValidate(cmd.Context(),single,seconds)
		if err != nil { return err }
		if err := store.add(profile,single); err != nil { return err }
		if err := store.use(profile); err != nil { return fmt.Errorf("profile saved; select it with profile use: %w",err) }
		return productOutput(cmd,map[string]string{"current":profile,"context":source})
	})
	cmd.Flags().StringVar(&source,"context","","Source Argo CD context")
	cmd.Flags().IntVar(&seconds,"timeout-seconds",30,"Identity request timeout")
	productOutputFlags(cmd)
	return cmd
}
