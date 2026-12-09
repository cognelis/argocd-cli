package commands

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"time"

	"github.com/spf13/cobra"
)

func addAccountSessions(root *cobra.Command, store *productStore, selected func() (string, error), resolve endpointResolver) {
	account, _, _ := root.Find([]string{"account"})
	for _, name := range []string{"session-token", "update-password"} {
		c, _, _ := account.Find([]string{name})
		if c == account {
			c = &cobra.Command{Use: name, Short: "Display the session token"}
			if name == "session-token" {
				c.Flags().StringP("output", "o", "", "Output format (json)")
			} else {
				c.Short = "Change an account password"
				c.Flags().String("account", "", "Account to change")
				c.Flags().String("current-password", "", "Current password of the authenticated user")
				c.Flags().String("new-password", "", "New password")
			}
			account.AddCommand(c)
		}
		c.Args = cobra.NoArgs
		c.Run = nil
		c.Annotations = map[string]string{"native-action": "true"}
		c.RunE = func(c *cobra.Command, _ []string) error {
			seconds, _ := c.Flags().GetInt("timeout-seconds")
			ctx, cancel := context.WithTimeout(c.Context(), time.Duration(seconds)*time.Second)
			defer cancel()
			c.SetContext(ctx)
			if name == "update-password" {
				return updateNativePassword(c, store, selected, resolve)
			}
			var cfg productNative
			var profile string
			var err error
			if c.Flags().Changed("config") {
				if c.Flags().Changed("profile") {
					return errors.New("choose either --profile or --config")
				}
			} else {
				profile, err = selected()
				if err != nil {
					return err
				}
			}
			if profile != "" {
				for _, flag := range []string{"server", "auth-token", "argocd-context"} {
					if c.Flags().Changed(flag) {
						return fmt.Errorf("selected profile conflicts with --%s", flag)
					}
				}
				_, cfg, err = store.sessionConfig(ctx, profile)
				if err == nil {
					cfg, err = cfg.selected(cfg.Current)
				}
			} else {
				path, _ := c.Flags().GetString("config")
				name, _ := c.Flags().GetString("argocd-context")
				cfg, err = renewingFileBinding(c.Context(), path, name)
			}
			if err != nil {
				return err
			}
			if len(cfg.Users) != 1 {
				return errors.New("no current session")
			}
			token, _ := cfg.Users[0]["auth-token"].(string)
			refresh, _ := cfg.Users[0]["refresh-token"].(string)
			return printSessionToken(c, token, refresh != "")
		}
	}
}

func printSessionToken(c *cobra.Command, token string, refresh bool) error {
	var claims sessionClaims
	if token == "" || !readTokenClaims(token, &claims) {
		return errors.New("invalid session token; log in again")
	}
	now := float64(time.Now().UnixNano()) / 1e9
	if (claims.Exp != nil && now >= *claims.Exp) || (claims.Nbf != nil && now < *claims.Nbf) {
		return errors.New("session token is expired or not yet valid")
	}
	format, _ := c.Flags().GetString("output")
	if format == "" {
		_, err := fmt.Fprintln(c.OutOrStdout(), token)
		return err
	}
	if format != "json" {
		return errors.New("choose JSON output or omit --output for the token")
	}
	kind := "sso"
	if claims.Iss == "argocd" {
		kind = "local"
	}
	out := map[string]any{"type": kind, "issuer": claims.Iss, "username": claims.username(), "token": token, "has_refresh_token": refresh}
	for field, value := range map[string]*float64{"expires_at": claims.Exp, "issued_at": claims.Iat} {
		if value != nil {
			out[field] = time.Unix(int64(*value), 0).UTC().Format(time.RFC3339)
		}
	}
	return writeNativeObject(c, out, "json")
}

func updateNativePassword(c *cobra.Command, store *productStore, selected func() (string, error), resolve endpointResolver) error {
	p, err := resolve(c)
	if err != nil {
		return err
	}
	defer p.client.Close()
	id, err := p.client.UserInfo(c.Context(), p.token)
	if err != nil {
		return err
	}
	if !id.LoggedIn || id.Username == "" {
		return errors.New("not logged in")
	}
	f := c.Flags()
	account, _ := f.GetString("account")
	if account == "" {
		account = id.Username
	}
	// Read the local revision before changing a password, so a concurrent switch cannot receive another user's token.
	var session localSession
	var binding productNative
	save := account == id.Username && !f.Changed("server") && !f.Changed("auth-token")
	if save {
		session, err = store.localSession(c, selected)
		if errors.Is(err, os.ErrNotExist) {
			save = false
		} else if err != nil {
			return err
		}
		if save {
			name, _ := f.GetString("argocd-context")
			if name == "" {
				name = session.config.Current
			}
			binding, err = session.config.selected(name)
			if err != nil {
				return err
			}
			if stored, _ := binding.Users[0]["auth-token"].(string); stored != p.token {
				save = false
			}
		}
	}
	input := bufio.NewReader(io.LimitReader(c.InOrStdin(), 196609))
	current, _ := f.GetString("current-password")
	if id.Issuer == "argocd" && current == "" {
		current, err = readLoginField(c, input, "Current password: ", true)
		if err != nil {
			return err
		}
	}
	newPass, _ := f.GetString("new-password")
	if newPass == "" {
		newPass, err = readLoginField(c, input, "New password: ", true)
		if err != nil {
			return err
		}
		repeated, err := readLoginField(c, input, "Confirm new password: ", true)
		if err != nil {
			return err
		}
		if newPass != repeated {
			return errors.New("passwords do not match")
		}
	}
	body := map[string]string{"name": account, "newPassword": newPass, "currentPassword": current}
	if err := p.client.Invoke(c.Context(), "/account.AccountService/UpdatePassword", p.token, body, nil); err != nil {
		return err
	}
	fmt.Fprintln(c.OutOrStdout(), "Password updated")
	if !save {
		return nil
	}
	token, err := p.client.CreateSession(c.Context(), account, newPass)
	if err != nil {
		return fmt.Errorf("password changed; could not renew local session: %w", err)
	}
	if id, err := p.client.UserInfo(c.Context(), token); err != nil || !id.LoggedIn || id.Username != account {
		return errors.New("password changed; could not verify renewed session")
	}
	binding.Users[0]["auth-token"] = token
	delete(binding.Users[0], "refresh-token")
	if session.config.Login != nil && binding.Current == session.config.Current && session.config.Login.Username == account {
		session.config.Login.Password = newPass
	}
	if err := session.save(session.config); err != nil {
		return fmt.Errorf("password changed; could not save renewed session: %w", err)
	}
	fmt.Fprintf(c.OutOrStdout(), "Context '%s' updated\n", binding.Current)
	return nil
}
