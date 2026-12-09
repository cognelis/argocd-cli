package commands

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

type endpointResolver func(*cobra.Command) (*profileAPI, error)

func addRemoteActions(root *cobra.Command, resolve endpointResolver) {
	for _, group := range []struct {
		name    string
		actions []nativeAction
	}{
		{"account", nativeAccounts()},
		{"cluster", nativeClusters()},
		{"cert", nativeCertificates()},
		{"app", nativeApplications()},
		{"appset", nativeAppSets()},
		{"app actions", nativeAppActions()},
		{"gpg", nativeGPG()},
		{"proj", nativeProjects()},
		{"proj role", nativeProjectRoles()},
		{"proj source-integrity git policies", nativeIntegrityPolicies()},
		{"proj windows", nativeProjectWindows()},
		{"repo", nativeRepositories(false)},
		{"repocreds", nativeRepositories(true)},
	} {
		parent := nativeGroup(root, group.name)
		for _, action := range group.actions {
			cmd, _, _ := parent.Find([]string{action.command.Name()})
			if cmd == parent {
				cmd = action.command
				parent.AddCommand(cmd)
			} else {
				cmd.Run = nil
			}
			if cmd.Annotations == nil {
				cmd.Annotations = map[string]string{}
			}
			cmd.Annotations["native-action"] = "true"
			cmd.RunE = func(c *cobra.Command, a []string) error {
				if err := action.command.ValidateArgs(a); err != nil {
					return err
				}
				seconds, _ := c.Flags().GetInt("timeout-seconds")
				commandContext := c.Context()
				ctx, cancel := context.WithTimeout(commandContext, time.Duration(seconds)*time.Second)
				defer cancel()
				c.SetContext(ctx)
				p, err := resolve(c)
				c.SetContext(commandContext)
				if err != nil {
					return err
				}
				defer p.client.Close()
				if c.Name() != "get-user-info" {
					if _, err := p.client.Version(ctx, p.token); err != nil {
						return err
					}
				}
				return action.run(c, a, p)
			}
		}
	}
}

func nativeGroup(root *cobra.Command, path string) *cobra.Command {
	parent := root
	for _, part := range strings.Fields(path) {
		child, _, _ := parent.Find([]string{part})
		if child == parent {
			child = &cobra.Command{Use: part, Short: "Manage Argo CD " + part + " resources"}
			if part == "proj" {
				child.Aliases = []string{"project"}
			}
			parent.AddCommand(child)
		}
		parent = child
	}
	return parent
}

func nativeEndpoint(s *productStore, selected func() (string, error), resolveSpecial endpointResolver) endpointResolver {
	return func(c *cobra.Command) (*profileAPI, error) {
		var name string
		if !c.Flags().Changed("config") {
			var err error
			name, err = selected()
			if err != nil {
				return nil, err
			}
		}
		core, _ := c.Flags().GetBool("core")
		forward, _ := c.Flags().GetBool("port-forward")
		namespace, _ := c.Flags().GetString("port-forward-namespace")
		compat := core || forward || namespace != ""
		c.InheritedFlags().VisitAll(func(f *pflag.Flag) {
			if !f.Changed {
				return
			}
			switch f.Name {
			case "profile", "config-file", "timeout-seconds", "prompts-enabled", "loglevel", "logformat", "grpc-web", "grpc-web-root-path",
				"config", "argocd-context", "server", "auth-token", "server-crt", "client-crt", "client-crt-key",
				"insecure", "plaintext", "header", "http-retry-max":
			default:
				compat = true
			}
		})
		var p *profileAPI
		var err error
		if compat {
			err = errCompatibility
		} else {
			p, err = s.openProfile(c, name)
		}
		if resolveSpecial != nil && errors.Is(err, errCompatibility) {
			p, err = resolveSpecial(c)
		}
		return p, err
	}
}
