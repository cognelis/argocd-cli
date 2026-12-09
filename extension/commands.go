package commands

import (
	_ "embed"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/spf13/cobra"
	"sigs.k8s.io/yaml"
	argocdclient "github.com/argoproj/argo-cd/v3/pkg/apiclient"
)

//go:embed product_skill.md
var productSkill []byte

const productVersion = "0.1.0"

func productCmd(use, short string, count int, run func(*cobra.Command, []string) error) *cobra.Command {
	return &cobra.Command{Use: use, Short: short, Args: cobra.ExactArgs(count), RunE: run}
}

func addProfileCommands(root *cobra.Command, opts *argocdclient.ClientOptions) {
	root.Use = "argocd-cli"
	var name string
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
		current, err := store.current()
		if err != nil {
			return err
		}
		entries, err := os.ReadDir(store.dir())
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		items := []productInfo{}
		for _, entry := range entries {
			if !entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
				continue
			}
			b, err := os.ReadFile(filepath.Join(store.dir(), entry.Name(), "name"))
			if err != nil {
				return err
			}
			item, err := store.info(string(b))
			if err != nil {
				return err
			}
			items = append(items, item)
		}
		sort.Slice(items, func(i, j int) bool {
			return items[i].Name < items[j].Name
		})
		return productOutput(cmd, map[string]any{"current": current, "profiles": items})
	}
	show := func(cmd *cobra.Command, _ []string) error {
		item, err := resolve()
		if err != nil {
			return err
		}
		return productOutput(cmd, item)
	}
	profiles.AddCommand(productCmd("list", "List profiles and local session expiry", 0, list))
	profiles.AddCommand(productCmd("show", "Show selected profile", 0, show))
	config.AddCommand(productCmd("show", "Show profiles and default", 0, list))
	config.AddCommand(productCmd("path", "Print registry path", 0, func(cmd *cobra.Command, _ []string) error {
		_, err := fmt.Fprintln(cmd.OutOrStdout(), store.Path)
		return err
	}))
	var ctx string
	importProfile := func(cmd *cobra.Command, args []string) error {
		cfg, err := productRead(opts.ConfigPath)
		if err != nil {
			return err
		}
		single, err := cfg.selected(ctx)
		if err != nil {
			return err
		}
		if err := store.add(args[0], single); err != nil {
			return err
		}
		return productOutput(cmd, map[string]string{"name": args[0], "context": ctx})
	}
	add := productCmd("import NAME", "Copy one context from the official config", 1, importProfile)
	add.Flags().StringVar(&ctx, "context", "", "Exact context name to import")
	_ = add.MarkFlagRequired("context")
	profiles.AddCommand(add)
	profiles.AddCommand(productCmd("use NAME", "Select the default profile", 1, func(cmd *cobra.Command, args []string) error {
		if _, err := store.info(args[0]); err != nil {
			return err
		}
		if err := store.use(args[0]); err != nil {
			return err
		}
		return productOutput(cmd, map[string]string{"current": args[0]})
	}))
	var address string
	create := productCmd("add NAME", "Create a profile for an HTTPS Argo CD server", 1, func(cmd *cobra.Command, args []string) error {
		serverURL, err := url.Parse(address)
		if err != nil || serverURL.Scheme != "https" || serverURL.Hostname() == "" || serverURL.User != nil || serverURL.RawQuery != "" || serverURL.Fragment != "" {
			return errors.New("--url requires an HTTPS server URL")
		}
		server := serverURL.Host
		context := args[0]
		cfg := productNative{Current: context,
			Contexts: []map[string]any{{"name": context, "server": server, "user": context}},
			Servers: []map[string]any{{"server": server, "grpc-web-root-path": strings.TrimSuffix(serverURL.Path, "/")}},
			Users: []map[string]any{{"name": context}},
		}
		if err := store.add(context, cfg); err != nil {
			return err
		}
		return productOutput(cmd, map[string]string{"name": context, "server": server})
	})
	create.Flags().StringVar(&address, "url", "", "HTTPS server URL")
	_ = create.MarkFlagRequired("url")
	profiles.AddCommand(create)
	profiles.AddCommand(productCmd("remove NAME", "Remove the saved local profile", 1, func(cmd *cobra.Command, args []string) error {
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
	identityGroup := NewAccountCommand(opts)
	check, _, err := identityGroup.Find([]string{"get-user-info"})
	if err != nil || check.Name() != "get-user-info" {
		panic("upstream account get-user-info command missing")
	}
	identityGroup.RemoveCommand(check)
	check.Use = "check"
	check.Aliases = nil
	check.Short = "Check the current identity with the server"
	auth.AddCommand(check)
	var tokenStdin bool
	token := productCmd("set-token", "Save an existing Argo CD API token for one profile", 0, func(cmd *cobra.Command, _ []string) error {
		if !tokenStdin {
			return errors.New("pass the API token on stdin with --token-stdin")
		}
		item, err := resolve()
		if err != nil {
			return err
		}
		path, err := store.profile(item.Name)
		if err != nil {
			return err
		}
		cfg, err := productRead(path)
		if err != nil {
			return err
		}
		b, err := io.ReadAll(io.LimitReader(cmd.InOrStdin(), 65537))
		if err != nil {
			return err
		}
		value := strings.TrimRight(string(b), "\r\n")
		if len(b) > 65536 || value == "" || strings.ContainsAny(value, " \t\r\n") {
			return errors.New("invalid token input")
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
		cfg, err = productValidate(cmd.Context(), cfg, 30)
		if err != nil { return err }
		body, err := yaml.Marshal(cfg)
		if err != nil {
			return err
		}
		if err := productWrite(path, body); err != nil {
			return err
		}
		return productOutput(cmd, map[string]string{"name": item.Name, "source": "file"})
	})
	token.Flags().BoolVar(&tokenStdin, "token-stdin", false, "Read a token from standard input")
	auth.AddCommand(token)
	skills := productSkills()
	doctor := productCmd("doctor", "Check local profile configuration and expiry", 0, func(cmd *cobra.Command, _ []string) error {
		return productDoctor(cmd, store, name)
	})
	for _, group := range []*cobra.Command{profiles, config, auth, skills} {
		for _, child := range group.Commands() {
			if child.RunE != nil && child != check && child != login && child.Name() != "path" && !(group == skills && child.Name() == "show") {
				productOutputFlags(child)
			}
		}
	}
	productOutputFlags(doctor)
	initCmd := productInit(&store, &name, opts)
	root.AddCommand(profiles, config, auth, skills, doctor, initCmd)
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
			management := cmd == initCmd || cmd.Parent() == profiles || cmd.Parent() == config || cmd.Parent() != nil && cmd.Parent().Name() == "skills" || cmd == root || cmd.Name() == "status" && cmd.Parent() == auth
			if !management {
				// An explicit native config is always available for upstream scripts.
				if name != "" && root.PersistentFlags().Changed("config") {
					return errors.New("choose either --profile or --config")
				}
				if !root.PersistentFlags().Changed("config") {
					value, err := selected()
					if err != nil {
						return err
					}
					if value == "" && cmd.Parent() == auth {
						return errors.New("choose a profile with --profile NAME or profile use NAME")
					}
					if value != "" {
						if opts.ServerAddr != "" || root.PersistentFlags().Changed("argocd-context") {
							return errors.New("a selected profile supplies the server and context; use --config for a native override")
						}
						path, err := store.profile(value)
						if err != nil {
							return err
						}
						if _, err := os.Stat(path); err != nil {
							return fmt.Errorf("profile %q is unavailable: %w", value, err)
						}
						opts.ConfigPath = path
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

func productSkills() *cobra.Command {
	group := &cobra.Command{Use: "skills", Aliases: []string{"skill"}, Short: "Inspect and install the bundled Agent Skill"}
	group.AddCommand(productCmd("show", "Print the bundled English Skill", 0, func(cmd *cobra.Command, _ []string) error {
		_, err := cmd.OutOrStdout().Write(productSkill)
		return err
	}))
	for _, action := range []string{"install", "status"} {
		var target string
		cmd := productCmd(action, action + " bundled Skill", 0, func(cmd *cobra.Command, _ []string) error {
			home, err := os.UserHomeDir()
			if err != nil {
				return err
			}
			targets := []string{target}
			if target == "both" {
				targets = []string{"codex", "claude"}
			}
			state := map[string]string{}
			paths := map[string]string{}
			for _, name := range targets {
				var base string
				switch name {
					case "codex":
						base = os.Getenv("CODEX_HOME")
						if base == "" {
							base = filepath.Join(home, ".codex")
						}
				case "claude":
						base = os.Getenv("CLAUDE_CONFIG_DIR")
						if base == "" {
							base = filepath.Join(home, ".claude")
						}
				default:
						return fmt.Errorf("unknown skill target %q", name)
				}
				dir := filepath.Join(base, "skills", "argocd-cli")
				path := filepath.Join(dir, "SKILL.md")
				for _, p := range []string{filepath.Join(base, "skills"), dir, path} {
					s, err := os.Lstat(p)
					if errors.Is(err, os.ErrNotExist) {
						continue
					}
					if err != nil {
						return err
					}
					if s.Mode() & os.ModeSymlink != 0 {
						return fmt.Errorf("symbolic link at %s", p)
					}
					if (p == path && !s.Mode().IsRegular()) || (p != path && !s.IsDir()) {
						return fmt.Errorf("unexpected file at %s", p)
					}
				}
				b, err := os.ReadFile(path)
				switch {
					case errors.Is(err, os.ErrNotExist):
						state[name] = "missing"
				case err != nil:
						return err
				case string(b) == string(productSkill):
						state[name] = "current"
				default:
						state[name] = "modified"
				}
				paths[name] = path
			}
			if cmd.Name() == "install" {
				for _, name := range targets {
					if err := productWrite(paths[name], productSkill); err != nil {
						return err
					}
					state[name] = "current"
				}
			}
			return productOutput(cmd, map[string]any{"version": productVersion, "targets": state, "files": paths})
		})
		cmd.Flags().StringVar(&target, "target", "both", "codex, claude or both")
		group.AddCommand(cmd)
	}
	return group
}
