package commands

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"time"

	argocdclient "github.com/argoproj/argo-cd/v3/pkg/apiclient"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"sigs.k8s.io/yaml"
)

const productVersion = "0.1.0"

func productCmd(use, short string, count int, run func(*cobra.Command, []string) error) *cobra.Command {
	return &cobra.Command{Use: use, Short: short, Args: func(c *cobra.Command, a []string) error {
		if err := cobra.ExactArgs(count)(c, a); err != nil {
			return productUsage(err.Error())
		}
		return nil
	}, RunE: run}
}

func addProfileCommands(root *cobra.Command, opts *argocdclient.ClientOptions) {
	root.Use = "argocd-cli"
	var name string
	var seconds int
	root.PersistentFlags().IntVar(&seconds, "timeout-seconds", 30, "Request timeout in seconds (1-600)")
	var store productStore
	configHome := os.Getenv("XDG_CONFIG_HOME")
	if configHome == "" {
		home, _ := os.UserHomeDir()
		configHome = filepath.Join(home, ".config")
	}
	defaultConfig := filepath.Join(configHome, "argocd-cli", "config.json")
	if path := os.Getenv("ARGOCD_CLI_CONFIG"); path != "" {
		defaultConfig = path
	}
	root.PersistentFlags().StringVar(&store.Path, "config-file", defaultConfig, "Product profile registry")
	root.PersistentFlags().StringVar(&name, "profile", "", "Use this profile for one invocation")
	for _, key := range []string{"profile", "timeout-seconds", "config-file"} {
		f := root.PersistentFlags().Lookup(key)
		f.Value = &productOnce{Value: f.Value}
	}
	selected := func() (string, error) {
		if name != "" {
			return name, nil
		}
		return store.current()
	}
	resolve := func() (productInfo, error) {
		value, err := selected()
		if err != nil {
			return productInfo{}, err
		}
		if value == "" {
			return productInfo{}, errors.New("choose a profile with --profile NAME or profile use NAME")
		}
		return store.info(value)
	}
	profiles := &cobra.Command{Use: "profile", Short: "Manage isolated Argo CD sessions"}
	config := &cobra.Command{Use: "config", Short: "Inspect profile configuration"}
	list := func(cmd *cobra.Command, _ []string) error {
		st, err := store.state()
		if err != nil {
			return err
		}
		items := []productInfo{}
		for _, name := range st.names() {
			item, err := store.info(name)
			if err != nil {
				return err
			}
			items = append(items, item)
		}
		return productOutput(cmd, map[string]any{"current": st.Current, "profiles": items, "language": st.Language, "credentialStore": st.Backend})
	}
	show := func(cmd *cobra.Command, _ []string) error {
		item, err := resolve()
		if err != nil {
			return err
		}
		return productOutput(cmd, item)
	}
	profiles.AddCommand(productCmd("list", "List profiles and local session expiry", 0, list))
	profileShow := productCmd("show [NAME]", "Show selected profile", 0, func(c *cobra.Command, a []string) error {
		if len(a) == 0 {
			return show(c, a)
		}
		item, err := store.info(a[0])
		if err != nil {
			return err
		}
		return productOutput(c, item)
	})
	profileShow.Args = func(c *cobra.Command, a []string) error {
		if len(a) > 1 {
			return productUsage("profile show accepts one name")
		}
		return nil
	}
	profiles.AddCommand(profileShow)
	config.AddCommand(productCmd("show", "Show profiles and default", 0, list))
	config.AddCommand(productCmd("path", "Print registry path", 0, func(cmd *cobra.Command, _ []string) error {
		return productOutput(cmd, map[string]string{"path": store.Path})
	}))
	use := func(cmd *cobra.Command, args []string) error {
		if err := store.use(args[0]); err != nil {
			return err
		}
		return productOutput(cmd, map[string]string{"current": args[0]})
	}
	for _, g := range []*cobra.Command{profiles, config} {
		g.AddCommand(productCmd("use NAME", "Select the default profile", 1, use))
	}
	var address string
	create := productCmd("add NAME", "Create a profile for an HTTPS Argo CD server", 1, func(cmd *cobra.Command, args []string) error {
		name := args[0]
		cfg, err := productNewConfig(name, address)
		if err != nil {
			return err
		}
		if _, err := store.profile(args[0]); err != nil {
			return productUsage(err.Error())
		}
		if dry, _ := cmd.Flags().GetBool("dry-run"); dry {
			return productOutput(cmd, map[string]any{"executed": false, "name": name, "server": cfg.Servers[0]["server"]})
		}
		if err := store.add(name, cfg); err != nil {
			return err
		}
		return productOutput(cmd, map[string]any{"name": name, "server": cfg.Servers[0]["server"]})
	})
	create.Flags().Bool("dry-run", false, "Preview profile creation offline")
	create.Flags().StringVar(&address, "url", "", "HTTPS server URL")
	_ = create.MarkFlagRequired("url")
	profiles.AddCommand(create)
	profiles.AddCommand(productCmd("remove NAME", "Remove the saved local profile", 1, func(cmd *cobra.Command, args []string) error {
		if _, err := store.profile(args[0]); err != nil {
			return productUsage(err.Error())
		}
		if dry, _ := cmd.Flags().GetBool("dry-run"); dry {
			return productOutput(cmd, map[string]any{"executed": false, "name": args[0]})
		}
		if err := store.remove(args[0]); err != nil {
			return err
		}
		return productOutput(cmd, map[string]string{"removed": args[0]})
	}))
	auth := &cobra.Command{Use: "auth", Short: "Check or renew authentication"}
	auth.AddCommand(productCmd("status", "Show locally recorded session expiry", 0, show))
	login := NewReloginCommand(opts)
	login.Use = "login"
	login.Short = "Renew the selected session"
	auth.AddCommand(login)
	check := productCmd("check", "Verify the identity with the server", 0, func(cmd *cobra.Command, _ []string) error {
		value, err := selected()
		if err != nil {
			return err
		}
		ref, body, err := store.read(value)
		if err != nil {
			return err
		}
		var cfg productNative
		if err := yaml.Unmarshal(body, &cfg); err != nil {
			return errors.New("invalid profile")
		}
		checked, identity, err := productValidate(cmd.Context(), cfg)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(checked.Users, cfg.Users) {
			if err := store.put(value, checked, &ref, false, ""); err != nil {
				return err
			}
		}
		return productOutput(cmd, map[string]any{"name": value, "username": identity.Username, "loggedIn": identity.LoggedIn})
	})
	auth.AddCommand(check)
	auth.AddCommand(productCmd("logout", "Remove credentials from the selected local profile", 0, func(cmd *cobra.Command, _ []string) error {
		n, err := selected()
		if err != nil {
			return err
		}
		ref, b, err := store.read(n)
		if err != nil {
			return err
		}
		var cfg productNative
		if err := yaml.Unmarshal(b, &cfg); err != nil {
			return errors.New("invalid profile")
		}
		for _, u := range cfg.Users {
			delete(u, "auth-token")
			delete(u, "refresh-token")
		}
		if err := store.put(n, cfg, &ref, false, ""); err != nil {
			return err
		}
		return productOutput(cmd, map[string]string{"name": n, "status": "missing"})
	}))
	var tokenStdin bool
	token := productCmd("set-token", "Save an existing Argo CD API token for one profile", 0, func(cmd *cobra.Command, _ []string) error {
		if !tokenStdin {
			return errors.New("pass the API token on stdin with --token-stdin")
		}
		item, err := resolve()
		if err != nil {
			return err
		}
		ref, b, err := store.read(item.Name)
		if err != nil {
			return err
		}
		var cfg productNative
		if err := yaml.Unmarshal(b, &cfg); err != nil {
			return errors.New("invalid profile")
		}
		value, err := productToken(cmd.InOrStdin())
		if err != nil {
			return err
		}
		ctx, err := productEntry(cfg.Contexts, "name", cfg.Current)
		if err != nil {
			return err
		}
		userName, _ := ctx["user"].(string)
		u, err := productEntry(cfg.Users, "name", userName)
		if err != nil {
			return err
		}
		u["auth-token"] = value
		delete(u, "refresh-token")
		cfg, _, err = productValidate(cmd.Context(), cfg)
		if err != nil {
			return err
		}
		if err := store.put(item.Name, cfg, &ref, false, ""); err != nil {
			return err
		}
		return productOutput(cmd, map[string]string{"name": item.Name, "source": ref.Backend})
	})
	token.Flags().BoolVar(&tokenStdin, "token-stdin", false, "Read a token from standard input")
	auth.AddCommand(token)
	config.AddCommand(productConfigSet(&store))
	skills := productSkills()
	completion, _, _ := root.Find([]string{"completion"})
	productCompletion(completion, &store)
	remove, _, _ := profiles.Find([]string{"remove"})
	remove.Flags().Bool("dry-run", false, "Preview profile removal offline")
	doctor := productCmd("doctor", "Check local profile configuration and expiry", 0, func(cmd *cobra.Command, _ []string) error {
		return productDoctor(cmd, store, name)
	})
	initCmd := productInit(&store, &name)
	root.AddCommand(profiles, config, auth, skills, doctor, initCmd)
	for _, cmd := range append(append(append(append(profiles.Commands(), config.Commands()...), auth.Commands()...), skills.Commands()...), doctor, initCmd, completion) {
		if cmd == login {
			continue
		}
		productOutputFlags(cmd)
		cmd.Annotations = map[string]string{"product": "true"}
		cmd.Flags().VisitAll(func(f *pflag.Flag) { f.Value = &productOnce{Value: f.Value} })
		cmd.SetFlagErrorFunc(func(_ *cobra.Command, err error) error { return productUsage(err.Error()) })
	}
	for _, g := range []*cobra.Command{profiles, config, skills, auth} {
		g.Annotations = map[string]string{"product": "true"}
		g.Args = func(c *cobra.Command, args []string) error {
			if len(args) > 0 {
				return productUsage("unknown subcommand for " + c.Name())
			}
			return nil
		}
		g.RunE = func(c *cobra.Command, args []string) error {
			if c == profiles || c == config {
				return list(c, args)
			}
			return c.Help()
		}
		if g == profiles || g == config {
			productOutputFlags(g)
		}
	}
	productCompletions(root, &store)
	// Apply the config before upstream persistent pre-runs (including core mode).
	// Preserve the nearest inherited persistent hook under Cobra's default semantics.
	var bind func(*cobra.Command, func(*cobra.Command, []string) error)
	bind = func(c *cobra.Command, inherited func(*cobra.Command, []string) error) {
		before := inherited
		if c.PersistentPreRunE != nil {
			before = c.PersistentPreRunE
		} else if f := c.PersistentPreRun; f != nil {
			before = func(cmd *cobra.Command, args []string) error {
				f(cmd, args)
				return nil
			}
		}
		for _, child := range c.Commands() {
			bind(child, before)
		}
		if !c.Runnable() {
			return
		}
		c.PersistentPreRunE = func(cmd *cobra.Command, args []string) error {
			managed := cmd.Annotations["product"] == "true"
			if root.PersistentFlags().Changed("profile") && name == "" {
				return productUsage("empty profile name")
			}
			if managed && name != "" && cmd != initCmd {
				dry, _ := cmd.Flags().GetBool("dry-run")
				if !dry {
					st, err := store.state()
					if err != nil {
						return err
					}
					if _, ok := st.Profiles[name]; !ok {
						return fmt.Errorf("unknown profile %q", name)
					}
				}
			}
			if seconds < 1 || seconds > 600 {
				return productUsage("--timeout-seconds must be between 1 and 600")
			}
			if root.PersistentFlags().Changed("timeout-seconds") || cmd == check || cmd == token {
				ctx, cancel := context.WithTimeout(cmd.Context(), time.Duration(seconds)*time.Second)
				cmd.SetContext(ctx)
				opts.RequestContext = ctx
				old := cmd.PostRunE
				cmd.PostRunE = func(c *cobra.Command, a []string) error {
					defer cancel()
					if old != nil {
						return old(c, a)
					}
					if c.PostRun != nil {
						c.PostRun(c, a)
					}
					return nil
				}
			}
			if managed && (cmd == initCmd || cmd == check || cmd == token) {
				productClearEnv()
			}
			if !managed && cmd != root {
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
						if err := store.bindNative(value); err != nil {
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
			if before != nil {
				return before(cmd, args)
			}
			return nil
		}
	}
	bind(root, nil)
	// Keep native "version" and its client/server flags. Standalone product
	// version flags are handled before Cobra's argument parsing.
	if len(os.Args) == 2 && (os.Args[1] == "--version" || os.Args[1] == "-V" || os.Args[1] == "-v") {
		fmt.Println(productVersion)
		os.Exit(0)
	}
}

func productClearEnv() {
	os.Unsetenv(argocdclient.EnvArgoCDServer)
	os.Unsetenv(argocdclient.EnvArgoCDAuthToken)
}
