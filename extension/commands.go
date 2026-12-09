package commands

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/argoproj/argo-cd/v3/cmd/argocd/commands/headless"
	"github.com/argoproj/argo-cd/v3/common"
	argocdclient "github.com/argoproj/argo-cd/v3/pkg/apiclient"
	"github.com/spf13/cobra"
)

func AddProfileCommands(root *cobra.Command, opts *argocdclient.ClientOptions) {
	version, _, _ := root.Find([]string{"version"})
	login := NewReloginCommand(opts)
	var prepareSpecial func() error
	resolveSpecial := func(c *cobra.Command) (*profileAPI, error) {
		if prepareSpecial != nil {
			if err := prepareSpecial(); err != nil {
				return nil, err
			}
		}
		client, token, err := argocdclient.ProductEndpoint(headless.NewClientOrDie(opts, c))
		if err != nil {
			return nil, err
		}
		return &profileAPI{client, token}, nil
	}
	addProductCommands(root, version, login, resolveSpecial, func(store *productStore, selected func() (string, error)) {
		var bind func(*cobra.Command)
		bind = func(c *cobra.Command) {
			for _, child := range c.Commands() {
				bind(child)
			}
			// Only extend existing persistent hooks, so Cobra still inherits the closest one.
			if c != root && c.PersistentPreRun == nil && c.PersistentPreRunE == nil {
				return
			}
			before, beforeE := c.PersistentPreRun, c.PersistentPreRunE
			c.PersistentPreRunE = func(cmd *cobra.Command, args []string) error {
				prepareSpecial = nil
				opts.RequestContext = cmd.Context()
				name, _ := root.PersistentFlags().GetString("profile")
				seconds, _ := root.PersistentFlags().GetInt("timeout-seconds")
				if cmd.Annotations["product"] == "true" {
					productClearEnv()
				}
				if cmd.Annotations["product"] != "true" && cmd != root {
					nativeConfig := root.PersistentFlags().Changed("config")
					if name != "" && nativeConfig {
						return errors.New("choose either --profile or --config")
					}
					if !nativeConfig {
						value, err := selected()
						if err != nil {
							return err
						}
						if value == "" && cmd == login {
							return errors.New("choose a profile")
						}
						if value != "" {
							nativeAuth := cmd == login || (cmd.Parent() == root && (cmd.Name() == "login" || cmd.Name() == "relogin" || cmd.Name() == "logout"))
							configure := func() error {
								return store.bindNative(value, nativeAuth, opts, func() error {
									ctx, cancel := context.WithTimeout(cmd.Context(), time.Duration(seconds)*time.Second)
									defer cancel()
									_, _, err := store.sessionConfig(ctx, value)
									return err
								})
							}
							if cmd.Annotations["native-action"] == "true" && !(nativeAuth && (opts.PortForward || opts.PortForwardNamespace != "")) {
								prepareSpecial = configure
							} else if err := configure(); err != nil {
								return err
							}
							for _, flag := range []string{"server", "argocd-context", "auth-token"} {
								if root.PersistentFlags().Changed(flag) {
									return fmt.Errorf("selected profile conflicts with --%s", flag)
								}
							}
							productClearEnv()
							opts.AuthToken = ""
							opts.ServerAddr = ""
							opts.ConfigPath, _ = store.profile(value)
							if err := os.MkdirAll(filepath.Dir(opts.ConfigPath), 0700); err != nil {
								return err
							}
							if err := os.Setenv("ARGOCD_CONFIG_DIR", filepath.Dir(opts.ConfigPath)); err != nil {
								return err
							}
							if cmd.Name() == "login" && cmd.Parent() == root && len(args) == 1 {
								info, err := store.info(value)
								if err != nil {
									return err
								}
								if info.Server != "" && info.Server != args[0] {
									return errors.New("login server differs from selected profile")
								}
							}
						}
					}
				}
				if beforeE != nil {
					return beforeE(cmd, args)
				}
				if before != nil {
					before(cmd, args)
				}
				return nil
			}
		}
		bind(root)
	})

	// Standalone version flags are handled before Cobra's argument parsing.
	if len(os.Args) == 2 && (os.Args[1] == "--version" || os.Args[1] == "-V" || os.Args[1] == "-v") {
		fmt.Println(productVersion)
		os.Exit(0)
	}
}

func productClearEnv() {
	os.Unsetenv(argocdclient.EnvArgoCDServer)
	os.Unsetenv(argocdclient.EnvArgoCDAuthToken)
}

func productReferenceVersion() map[string]string {
	v := common.GetVersion()
	return map[string]string{"Version": v.Version, "BuildDate": v.BuildDate, "GitCommit": v.GitCommit, "GitTag": v.GitTag, "GitTreeState": v.GitTreeState, "GoVersion": v.GoVersion, "Compiler": v.Compiler, "Platform": v.Platform, "KubectlVersion": v.KubectlVersion, "ExtraBuildInfo": v.ExtraBuildInfo}
}
