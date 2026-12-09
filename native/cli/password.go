package commands

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gofrs/flock"
	"github.com/spf13/cobra"
	"golang.org/x/term"
)

func productSetPassword(s *productStore, selected func() (string, error)) *cobra.Command {
	var username string
	var stdin bool
	cmd := productCmd("set-password", "Save a local account password and automatically renew its session", 0, func(cmd *cobra.Command, _ []string) error {
		name, err := selected()
		if err != nil {
			return err
		}
		ref, cfg, err := s.readConfig(name)
		if err != nil {
			return err
		}
		binding, err := cfg.selected(cfg.Current)
		if err != nil {
			return err
		}
		server := binding.Servers[0]
		// Upgrade previously unverified profiles only after this verified login succeeds.
		delete(server, "insecure")
		delete(server, "plain-text")
		if ca, _ := cmd.Flags().GetString("server-crt"); ca != "" {
			pem, err := os.ReadFile(ca)
			if err != nil {
				return err
			}
			server["certificate-authority-data"] = base64.StdEncoding.EncodeToString(pem)
		}
		var pass []byte
		if term.IsTerminal(int(os.Stdin.Fd())) && !stdin {
			fmt.Fprintf(cmd.ErrOrStderr(), "Password for %s at %s (save to %s): ", username, server["server"], ref.Backend)
			pass, err = term.ReadPassword(int(os.Stdin.Fd()))
			fmt.Fprintln(cmd.ErrOrStderr())
		} else if stdin && !term.IsTerminal(int(os.Stdin.Fd())) {
			pass, err = io.ReadAll(io.LimitReader(cmd.InOrStdin(), 65537))
		} else {
			return errors.New("enter the password at the hidden terminal prompt or pipe it with --password-stdin")
		}
		if err != nil {
			return err
		}
		value := strings.TrimSuffix(strings.TrimSuffix(string(pass), "\n"), "\r")
		if username == "" || value == "" || len(pass) > 65536 || strings.ContainsAny(value, "\r\n") {
			return errors.New("supply a username and one nonempty password")
		}
		cfg.Login = &productLogin{Username: username, Password: value}
		seconds, _ := cmd.Flags().GetInt("timeout-seconds")
		ctx, cancel := context.WithTimeout(cmd.Context(), time.Duration(seconds)*time.Second)
		defer cancel()
		checked, identity, err := productValidate(ctx, cfg, true)
		if err != nil {
			return err
		}
		if err := s.put(name, checked, &ref, false, ""); err != nil {
			return err
		}
		return productOutput(cmd, map[string]any{"name": name, "username": identity.Username, "credentialStore": ref.Backend, "autoRenew": true})
	})
	cmd.Flags().StringVar(&username, "username", "", "Argo CD local account name")
	_ = cmd.MarkFlagRequired("username")
	cmd.Flags().BoolVar(&stdin, "password-stdin", false, "Read the password from standard input")
	return cmd
}

func (cfg productNative) needsPasswordSession() (bool, error) {
	if cfg.Login == nil {
		return false, nil
	}
	selected, err := cfg.selected(cfg.Current)
	if err != nil {
		return false, err
	}
	token, _ := selected.Users[0]["auth-token"].(string)
	return productSessionDue(token), nil
}

func productSessionDue(token string) bool {
	expiry := productExpiry(token)
	return token == "" || (!expiry.IsZero() && !expiry.After(time.Now()))
}

// Serialize password exchanges per profile. Ordinary operations use their cached token.
func (s productStore) sessionConfig(ctx context.Context, name string) (productRef, productNative, error) {
	ref, cfg, err := s.readConfig(name)
	if err != nil {
		return ref, cfg, err
	}
	if due, err := cfg.needsPasswordSession(); !due || err != nil {
		return ref, cfg, err
	}
	path, err := s.profile(name)
	if err != nil {
		return ref, cfg, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return ref, cfg, err
	}
	lock := flock.New(path+".session.lock", flock.SetPermissions(0600))
	ok, err := lock.TryLockContext(ctx, 50*time.Millisecond)
	if err != nil {
		return ref, cfg, err
	}
	if !ok {
		return ref, cfg, errors.New("could not acquire the profile session lock")
	}
	defer lock.Unlock()
	ref, cfg, err = s.readConfig(name)
	if err != nil {
		return ref, cfg, err
	}
	if due, err := cfg.needsPasswordSession(); !due || err != nil {
		return ref, cfg, err
	}
	checked, _, err := productValidate(ctx, cfg, true)
	if err != nil {
		return ref, cfg, err
	}
	if err := s.put(name, checked, &ref, false, ""); err != nil {
		return ref, cfg, err
	}
	return s.readConfig(name)
}
