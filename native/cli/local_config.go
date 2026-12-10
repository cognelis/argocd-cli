package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"text/tabwriter"
	"time"

	"github.com/gofrs/flock"
	"github.com/spf13/cobra"
	"sigs.k8s.io/yaml"
)

type localSession struct {
	config productNative
	path   string
	save   func(productNative) error
}

func (s productStore) localSession(c *cobra.Command, selected func() (string, error)) (localSession, error) {
	var session localSession
	f := c.Flags()
	var name string
	var err error
	if f.Changed("config") {
		if f.Changed("profile") {
			return session, errors.New("choose either --profile or --config")
		}
	} else if name, err = selected(); err != nil {
		return session, err
	} else if name == "" && c.Name() == "login" && c.Parent() != c.Root() {
		return session, productConfigError{errors.New("choose a profile")}
	}
	if name != "" {
		for _, flag := range []string{"server", "auth-token", "argocd-context"} {
			if f.Changed(flag) {
				return session, fmt.Errorf("selected profile conflicts with --%s", flag)
			}
		}
		ref, cfg, err := s.readConfig(name)
		if err != nil {
			return session, err
		}
		session.config = cfg
		session.path, err = s.profile(name)
		session.save = func(updated productNative) error { return s.put(name, updated, &ref, false, "") }
		return session, err
	}
	path, _ := f.GetString("config")
	return readLocalSessionFile(path, c.Name() == "login" && c.Parent() == c.Root())
}

func readLocalSessionFile(path string, create bool) (localSession, error) {
	session := localSession{path: path}
	raw, err := os.ReadFile(path)
	newFile := create && errors.Is(err, os.ErrNotExist)
	if !newFile {
		if err != nil {
			return session, err
		}
		if err := yaml.Unmarshal(raw, &session.config); err != nil {
			return session, errors.New("invalid Argo CD config")
		}
	}
	session.save = func(updated productNative) error {
		if err := os.MkdirAll(filepath.Dir(session.path), 0700); err != nil {
			return err
		}
		lock := flock.New(session.path+".lock", flock.SetPermissions(0600))
		if err := lock.Lock(); err != nil {
			return err
		}
		defer lock.Unlock()
		current, err := os.ReadFile(session.path)
		if err != nil && !(newFile && errors.Is(err, os.ErrNotExist)) {
			return err
		}
		if (newFile && err == nil) || !bytes.Equal(current, raw) {
			return errors.New("configuration changed; retry")
		}
		// Preserve extra top-level settings written by newer Argo CD clients.
		fields := map[string]json.RawMessage{}
		if !newFile {
			if err := yaml.Unmarshal(raw, &fields); err != nil || fields == nil {
				return errors.New("invalid Argo CD config")
			}
		}
		next, err := json.Marshal(updated)
		if err != nil {
			return err
		}
		delete(fields, "password-login")
		delete(fields, "prompts-enabled")
		if err := json.Unmarshal(next, &fields); err != nil {
			return err
		}
		b, err := yaml.Marshal(fields)
		if err != nil {
			return err
		}
		return productWrite(session.path, b)
	}
	return session, nil
}

func addLocalSessionCommands(root *cobra.Command, store *productStore, selected func() (string, error)) {
	contextCmd := &cobra.Command{Use: "context [CONTEXT]", Aliases: []string{"ctx"}, Short: "Switch between contexts", Args: cobra.MaximumNArgs(1), RunE: func(c *cobra.Command, args []string) error {
		session, err := store.localSession(c, selected)
		if err != nil {
			return err
		}
		cfg := session.config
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
		prev := filepath.Join(filepath.Dir(session.path), ".prev-ctx")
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
			if err := session.save(cfg); err != nil {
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
		if err := session.save(cfg); err != nil {
			return err
		}
		if err := productWrite(prev, []byte(old)); err != nil {
			return err
		}
		_, err = fmt.Fprintf(c.OutOrStdout(), "Switched to context '%s'\n", target)
		return err
	}}
	contextCmd.Flags().Bool("delete", false, "Delete the named context")
	contextCmd.Annotations = map[string]string{"product": "true"}
	root.AddCommand(contextCmd)

	configure, _, _ := root.Find([]string{"configure"})
	if configure == root {
		configure = &cobra.Command{Use: "configure", Short: "Manage local configuration"}
		root.AddCommand(configure)
	}
	configure.Args = cobra.NoArgs
	configure.Run = nil
	configure.Annotations = map[string]string{"product": "true"}
	configure.Flags().Bool("prompts-enabled", false, "Enable optional interactive prompts")
	configure.RunE = func(c *cobra.Command, _ []string) error {
		session, err := store.localSession(c, selected)
		if err != nil {
			return err
		}
		if c.Flags().Changed("prompts-enabled") {
			session.config.PromptsEnabled, _ = c.Flags().GetBool("prompts-enabled")
		}
		if err := session.save(session.config); err != nil {
			return err
		}
		fmt.Fprintf(c.OutOrStdout(), "Successfully updated the following configuration settings:\nprompts-enabled: %t\n", session.config.PromptsEnabled)
		return nil
	}
	logout := &cobra.Command{Use: "logout CONTEXT", Short: "Log out from Argo CD", Args: cobra.ExactArgs(1), Annotations: map[string]string{"product": "true"}}
	logout.RunE = func(c *cobra.Command, args []string) error {
		session, err := store.localSession(c, selected)
		if err != nil {
			return err
		}
		binding, err := session.config.selected(args[0])
		if err != nil {
			return err
		}
		if err := applyPromptSetting(c, session.config); err != nil {
			return err
		}
		ok, err := confirmAction(c, fmt.Sprintf("Log out from '%s'? [y/n] ", args[0]))
		if err != nil {
			return err
		}
		if !ok {
			fmt.Fprintln(c.OutOrStdout(), "Logout cancelled")
			return nil
		}
		user := binding.Users[0]
		var revokeErr error
		if token, _ := user["auth-token"].(string); token != "" {
			client, err := nativeTransport(c, binding.Servers[0])
			if err != nil {
				return err
			}
			defer client.Close()
			seconds, _ := c.Flags().GetInt("timeout-seconds")
			ctx, cancel := context.WithTimeout(c.Context(), time.Duration(seconds)*time.Second)
			defer cancel()
			revokeErr = client.Logout(ctx, token)
		}
		delete(user, "auth-token")
		delete(user, "refresh-token")
		if session.config.Login != nil {
			active, err := session.config.selected(session.config.Current)
			if err != nil {
				return err
			}
			if active.Users[0]["name"] == user["name"] {
				session.config.Login = nil
			}
		}
		if err := session.save(session.config); err != nil {
			return err
		}
		fmt.Fprintf(c.OutOrStdout(), "Logged out from '%s'\n", args[0])
		if revokeErr != nil {
			return fmt.Errorf("local credentials removed; server logout failed: %w", revokeErr)
		}
		return nil
	}
	root.AddCommand(logout)
}

func applyPromptSetting(c *cobra.Command, cfg productNative) error {
	f := c.Flags().Lookup("prompts-enabled")
	if f != nil && !f.Changed {
		return f.Value.Set(strconv.FormatBool(cfg.PromptsEnabled))
	}
	return nil
}
