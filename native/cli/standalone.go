package commands

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"text/tabwriter"

	"github.com/cognelis/argocd-cli/native/api"
	"github.com/spf13/cobra"
)

func productGRPCSession(ctx context.Context, cfg productNative, exchange bool) (productNative, *api.Identity, error) {
	return cfg, nil, errors.New("this profile requires Kubernetes core mode or OIDC session refresh")
}

func NewRoot() *cobra.Command {
	root := &cobra.Command{Use: "argocd-cli", Short: "Operate Argo CD with an isolated profile", SilenceUsage: true, SilenceErrors: true}
	root.PersistentFlags().String("logformat", "json", "Log format (json or text)")
	root.PersistentFlags().String("loglevel", "info", "Logging level (debug, info, warn or error)")
	root.PersistentFlags().Bool("prompts-enabled", false, "Confirm optional interactive actions")
	root.PersistentFlags().String("server-crt", "", "Trust this PEM certificate for the server")
	root.PersistentFlags().Bool("grpc-web", false, "Use gRPC-Web for API calls")
	root.PersistentFlags().String("grpc-web-root-path", "", "Root path of the gRPC-Web ingress")
	root.PersistentFlags().String("config", upstreamConfigPath(), "Path to Argo CD config")
	root.PersistentFlags().String("argocd-context", "", "Argo CD context to use")
	root.PersistentFlags().String("server", os.Getenv("ARGOCD_SERVER"), "Argo CD server address")
	root.PersistentFlags().String("auth-token", os.Getenv("ARGOCD_AUTH_TOKEN"), "Argo CD authentication token")
	root.PersistentFlags().Bool("plaintext", false, "Disable TLS")
	root.PersistentFlags().Bool("insecure", false, "Skip server certificate verification")
	root.PersistentFlags().String("client-crt", "", "Client certificate file")
	root.PersistentFlags().String("client-crt-key", "", "Client certificate key file")
	root.PersistentFlags().StringSliceP("header", "H", nil, "Additional HTTP request headers")
	root.PersistentFlags().Int("http-retry-max", 0, "Number of connection retries")
	root.AddCommand(&cobra.Command{Use: "completion SHELL", Short: "Generate shell completion"})
	root.AddCommand(NewProductGroup("appset", "Manage ApplicationSets"))
	root.AddCommand(NewProductGroup("gpg", "Manage GPG keys used for signature verification"))
	var store *productStore
	var selected func() (string, error)
	contextCmd := &cobra.Command{Use: "context [CONTEXT]", Aliases: []string{"ctx"}, Short: "Switch between contexts", Args: cobra.MaximumNArgs(1), RunE: func(c *cobra.Command, args []string) error {
		n, err := selected()
		if err != nil {
			return err
		}
		ref, cfg, err := store.readConfig(n)
		if err != nil {
			return err
		}
		remove, _ := c.Flags().GetBool("delete")
		if len(args) == 0 {
			if remove {
				return errors.New("choose a context to delete")
			}
			w := tabwriter.NewWriter(c.OutOrStdout(), 0, 0, 2, ' ', 0)
			fmt.Fprintln(w, "CURRENT\tNAME\tSERVER")
			for _, row := range cfg.Contexts {
				mark := " "
				if row["name"] == cfg.Current {
					mark = "*"
				}
				fmt.Fprintf(w, "%s\t%v\t%v\n", mark, row["name"], row["server"])
			}
			return w.Flush()
		}
		target := args[0]
		path, err := store.profile(n)
		if err != nil {
			return err
		}
		prev := filepath.Join(filepath.Dir(path), ".prev-ctx")
		if target == "-" && !remove {
			b, err := os.ReadFile(prev)
			if err != nil {
				return err
			}
			target = string(b)
		}
		binding, err := cfg.selected(target)
		if err != nil {
			return err
		}
		if remove {
			removeRow := func(rows []map[string]any, key string, value any) []map[string]any {
				kept := rows[:0]
				for _, r := range rows {
					if r[key] != value {
						kept = append(kept, r)
					}
				}
				return kept
			}
			cfg.Contexts = removeRow(cfg.Contexts, "name", target)
			// Retain servers and subjects referenced by any other context.
			server, user := binding.Contexts[0]["server"], binding.Contexts[0]["user"]
			for _, row := range cfg.Contexts {
				if row["server"] == server {
					server = nil
				}
				if row["user"] == user {
					user = nil
				}
			}
			if server != nil {
				cfg.Servers = removeRow(cfg.Servers, "server", server)
			}
			if user != nil {
				cfg.Users = removeRow(cfg.Users, "name", user)
			}
			if cfg.Current == target {
				cfg.Current = ""
				cfg.Login = nil
			}
			if err := store.put(n, cfg, &ref, false, ""); err != nil {
				return err
			}
			_, err = fmt.Fprintf(c.OutOrStdout(), "Context '%s' deleted\n", target)
			return err
		}
		if cfg.Current == target {
			_, err = fmt.Fprintf(c.OutOrStdout(), "Already at context '%s'\n", target)
			return err
		}
		old := cfg.Current
		cfg.Current = target
		cfg.Login = nil
		if err := store.put(n, cfg, &ref, false, ""); err != nil {
			return err
		}
		if err := productWrite(prev, []byte(old)); err != nil {
			return err
		}
		_, err = fmt.Fprintf(c.OutOrStdout(), "Switched to context '%s'\n", target)
		return err
	}}
	contextCmd.Flags().Bool("delete", false, "Delete the named context")
	root.AddCommand(contextCmd)
	version := NewProductVersion()
	root.AddCommand(version)
	login := &cobra.Command{Use: "login", Short: "Renew the selected session", Args: cobra.NoArgs, RunE: func(c *cobra.Command, _ []string) error {
		name, err := selected()
		if err != nil {
			return err
		}
		ref, cfg, err := store.readConfig(name)
		if err != nil {
			return err
		}
		checked, id, err := productValidate(c.Context(), cfg, cfg.Login != nil)
		if err != nil {
			return err
		}
		if cfg.Login != nil {
			if err := store.put(name, checked, &ref, false, ""); err != nil {
				return err
			}
		}
		_, err = fmt.Fprintf(c.OutOrStdout(), "Logged in as '%s'\n", id.Username)
		return err
	}}
	addProductCommands(root, version, login, nil, func(s *productStore, choose func() (string, error)) { store = s; selected = choose })
	return root
}

func Run(args []string) int {
	if len(args) == 1 && (args[0] == "--version" || args[0] == "-v" || args[0] == "-V") {
		fmt.Println(productVersion)
		return 0
	}
	root := NewRoot()
	root.SetArgs(args)
	c, err := root.ExecuteC()
	if err == nil {
		return 0
	}
	if code := ProductCommandError(c, err); code != 0 {
		return code
	}
	fmt.Fprintln(os.Stderr, err)
	return 1
}

func productReferenceVersion() map[string]string {
	return map[string]string{"Version": "v3.5.0", "GitTag": "v3.5.0", "GitCommit": "e95e1be88a2da6c06bff5c2fe1791e4d233ed810", "GoVersion": runtime.Version(), "Compiler": runtime.Compiler, "Platform": runtime.GOOS + "/" + runtime.GOARCH}
}
