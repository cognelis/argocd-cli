package commands

import (
	"bufio"
	"context"
	"crypto/tls"
	"net/http"
	"time"
	"unicode/utf8"

	"errors"
	"fmt"
	"github.com/cognelis/argocd-cli/native/api"
	"io"
	"os"
	"strings"

	"github.com/spf13/cobra"
	"golang.org/x/term"
)

func nativeLoginFlags(c *cobra.Command, initial bool) {
	f := c.Flags()
	f.String("password", "", "Password of the account to authenticate")
	f.Int("sso-port", 8085, "Local port for the OAuth callback")
	f.String("callback", "", "OAuth callback base URL")
	f.Bool("sso-launch-browser", true, "Open the system browser for SSO login")
	if initial {
		f.String("username", "", "Username to authenticate")
		f.String("name", "", "Name for the saved context")
		f.Bool("sso", false, "Use single sign-on")
		f.Bool("skip-test-tls", false, "Skip the TLS preflight and use the configured transport")
	}
}

// Canonical terminal input can drop a long pasted token and its final Enter.
func readHidden(file *os.File, out io.Writer, prompt string) (value []byte, err error) {
	fd := int(file.Fd())
	state, err := term.MakeRaw(fd)
	if err != nil {
		return nil, err
	}
	defer func() {
		err = errors.Join(err, term.Restore(fd, state))
		fmt.Fprintln(out)
	}()
	fmt.Fprint(out, prompt)
	return readHiddenLine(bufio.NewReader(file))
}

func readHiddenLine(input *bufio.Reader) ([]byte, error) {
	var value []byte
	for {
		ch, err := input.ReadByte()
		if err != nil {
			return nil, err
		}
		switch ch {
		case '\r', '\n':
			if len(value) > maxCredentialBytes {
				return nil, productUsage("provide one credential of at most 64 KiB")
			}
			return value, nil
		case 3, 4:
			return nil, errors.New("credential entry cancelled")
		case '\b', 127:
			if len(value) <= maxCredentialBytes {
				_, n := utf8.DecodeLastRune(value)
				value = value[:len(value)-n]
			}
		case 21:
			value = value[:0]
		default:
			if len(value) <= maxCredentialBytes {
				value = append(value, ch)
			}
		}
	}
}

func readLoginField(c *cobra.Command, reader *bufio.Reader, prompt string, secret bool) (string, error) {
	in := c.InOrStdin()
	if file, ok := in.(*os.File); ok && term.IsTerminal(int(file.Fd())) {
		if secret {
			b, err := readHidden(file, c.ErrOrStderr(), prompt)
			return string(b), err
		}
		fmt.Fprint(c.ErrOrStderr(), prompt)
	}
	value, err := reader.ReadString('\n')
	if err != nil && !(errors.Is(err, io.EOF) && value != "") {
		return "", errors.New("credential input unavailable")
	}
	value = strings.TrimSuffix(strings.TrimSuffix(value, "\n"), "\r")
	if len(value) == 0 || len(value) > maxCredentialBytes {
		return "", errors.New("provide one credential of at most 64 KiB")
	}
	return value, nil
}

func nativeUpsert(rows []map[string]any, key string, row map[string]any) []map[string]any {
	for i, old := range rows {
		if old[key] == row[key] {
			rows[i] = row
			return rows
		}
	}
	return append(rows, row)
}

type sessionClaims struct {
	Iss, Sub, Name, Email string
	Federated             struct {
		UserID string `json:"user_id"`
	} `json:"federated_claims"`
	Exp, Nbf, Iat *float64
}

func (s sessionClaims) username() string {
	sub := s.Sub
	if s.Federated.UserID != "" {
		sub = s.Federated.UserID
	}
	user, _, _ := strings.Cut(sub, ":")
	return user
}

func nativeSignIn(c *cobra.Command, args []string, store *productStore, selected func() (string, error)) error {
	first := c.Name() == "login" && c.Parent() == c.Root()
	session, err := store.localSession(c, selected)
	if err != nil {
		return err
	}
	cfg := session.config
	contextName := cfg.Current
	if !first {
		if override, _ := c.Flags().GetString("argocd-context"); override != "" {
			contextName = override
		}
	}
	server := map[string]any{}
	user := map[string]any{}
	if contextName != "" {
		binding, err := cfg.selected(contextName)
		if err != nil {
			return err
		}
		server, user = binding.Servers[0], binding.Users[0]
	}
	core, _ := c.Flags().GetBool("core")
	if first {
		address := "kubernetes"
		if forwardingRequested(c) && len(args) == 0 {
			address = "port-forward"
		} else if !core {
			if len(args) != 1 {
				return errors.New("supply the Argo CD server address")
			}
			address = args[0]
		}
		if !c.Flags().Changed("config") {
			name, err := selected()
			if err != nil {
				return err
			}
			if name != "" && server["server"] != nil && server["server"] != address {
				return errors.New("login server differs from selected profile")
			}
		}
		if address != server["server"] {
			server = map[string]any{"server": address}
			for _, existing := range cfg.Servers {
				if existing["server"] == address {
					server = existing
					break
				}
			}
		}
		contextName, _ = c.Flags().GetString("name")
		server, err = nativeServerOptions(c, server)
		if err != nil {
			return err
		}
		if contextName == "" {
			contextName = address
			if path, _ := server["grpc-web-root-path"].(string); strings.Trim(path, "/") != "" {
				contextName += "/" + strings.Trim(path, "/")
			}
		}
		user = map[string]any{"name": contextName}
	} else {
		if contextName == "" {
			return errors.New("no current context; log in first")
		}
		server, err = nativeServerOptions(c, server)
		if err != nil {
			return err
		}
	}
	if core || (!first && server["core"] == true) {
		server["core"] = true
		if first {
			kcfg := coreKubeConfig(c)
			raw, err := kcfg.RawConfig()
			if err != nil {
				return err
			}
			current, _ := c.Flags().GetString("kube-context")
			if current == "" {
				current = raw.CurrentContext
			}
			server["kube-context"] = current
			ns, _, err := kcfg.Namespace()
			if err != nil {
				return err
			}
			server["kube-namespace"] = ns
			if file, _ := c.Flags().GetString("kubeconfig"); file != "" {
				server["kubeconfig"] = file
			}
		}
	} else {
		client, err := resolvedTransport(c, server)
		if err == nil && first {
			skip, _ := c.Flags().GetBool("skip-test-tls")
			if !skip && server["plain-text"] != true && server["insecure"] != true {
				err = probeLoginTLS(c, client, server)
				if err == nil && (server["plain-text"] == true || server["insecure"] == true) {
					client.Close()
					client, err = resolvedTransport(c, server)
				}
			}
			if err != nil && client != nil {
				client.Close()
			}
		}
		if err != nil {
			return err
		}
		defer client.Close()
		old, _ := user["auth-token"].(string)
		var claims sessionClaims
		readTokenClaims(old, &claims)
		sso, _ := c.Flags().GetBool("sso")
		password, _ := c.Flags().GetString("password")
		account, _, _ := strings.Cut(claims.Sub, ":")
		useToken := !first && c.Parent() != c.Root() && cfg.Login == nil && old != "" && password == "" && (claims.Iss == "" || strings.HasSuffix(claims.Sub, ":apiKey") || strings.HasPrefix(claims.Sub, "proj:"))
		var token, refresh string
		switch {
		case useToken:
			token = old
		case sso || (!first && claims.Iss != "" && claims.Iss != "argocd"):
			token, refresh, err = nativeBrowserLogin(c, client, claims.Iss)
		default:
			if first {
				account, _ = c.Flags().GetString("username")
			}
			if !first && cfg.Login != nil && contextName == cfg.Current {
				account = cfg.Login.Username
				if password == "" {
					password = cfg.Login.Password
				}
			}
			input := bufio.NewReader(io.LimitReader(c.InOrStdin(), 131073))
			if account == "" {
				account, err = readLoginField(c, input, "Username: ", false)
				if err != nil {
					return err
				}
			}
			if password == "" {
				password, err = readLoginField(c, input, "Password: ", true)
				if err != nil {
					return err
				}
			}
			if !first && cfg.Login != nil && contextName == cfg.Current {
				token, err = client.Login(c.Context(), account, password)
				if err == nil {
					cfg.Login.Password = password
				}
			} else {
				token, err = client.CreateSession(c.Context(), account, password)
			}
		}
		if err != nil {
			return err
		}
		id, err := client.UserInfo(c.Context(), token)
		if err != nil {
			return err
		}
		if !id.LoggedIn {
			return errors.New("server returned an anonymous identity")
		}
		if !first && cfg.Login != nil && id.Username != cfg.Login.Username {
			return errors.New("server returned an unexpected identity")
		}
		user["auth-token"] = token
		if refresh != "" {
			user["refresh-token"] = refresh
		} else if !useToken {
			delete(user, "refresh-token")
		}
		fmt.Fprintf(c.OutOrStdout(), "'%s' logged in successfully\n", id.Username)
	}
	if first {
		cfg.Login = nil
		cfg.Current = contextName
		cfg.Contexts = nativeUpsert(cfg.Contexts, "name", map[string]any{"name": contextName, "server": server["server"], "user": contextName})
		cfg.Servers = nativeUpsert(cfg.Servers, "server", server)
	}
	cfg.Users = nativeUpsert(cfg.Users, "name", user)
	if err := session.save(cfg); err != nil {
		return err
	}
	fmt.Fprintf(c.OutOrStdout(), "Context '%s' updated\n", contextName)
	return nil
}

func addNativeLogins(root, authLogin *cobra.Command, store *productStore, selected func() (string, error)) {
	for _, name := range []string{"login", "relogin", "auth-login"} {
		c := authLogin
		if name != "auth-login" {
			c, _, _ = root.Find([]string{name})
			if c == root {
				c = &cobra.Command{Use: name, Short: "Authenticate to Argo CD"}
				if name == "login" {
					c.Use = "login SERVER"
				}
				nativeLoginFlags(c, name == "login")
				root.AddCommand(c)
			}
		}
		if c.Flags().Lookup("sso-port") == nil {
			nativeLoginFlags(c, false)
		}
		c.Args = cobra.NoArgs
		if name == "login" {
			c.Args = cobra.MaximumNArgs(1)
		}
		c.Run = nil
		c.Annotations = map[string]string{"native-action": "true"}
		if c == authLogin {
			c.Annotations["product"] = "true"
			c.Args = productArgs(cobra.NoArgs)
		}
		c.RunE = func(c *cobra.Command, args []string) error {
			return nativeSignIn(c, args, store, selected)
		}
	}
}

func probeLoginTLS(c *cobra.Command, client *api.Client, server map[string]any) error {
	seconds, _ := c.Flags().GetInt("timeout-seconds")
	ctx, cancel := context.WithTimeout(c.Context(), time.Duration(seconds)*time.Second)
	defer cancel()
	if _, err := client.Version(ctx, ""); err != nil {
		var verify *tls.CertificateVerificationError
		option, field := "", ""
		switch {
		case errors.As(err, &verify):
			option, field = "--insecure", "insecure"
		case errors.Is(err, http.ErrSchemeMismatch):
			option, field = "--plaintext", "plain-text"
		default:
			return err
		}
		if in, ok := c.InOrStdin().(*os.File); !ok || !term.IsTerminal(int(in.Fd())) {
			return fmt.Errorf("TLS verification failed; configure the server CA or explicitly select %s", option)
		}
		in := c.InOrStdin()
		defer c.SetIn(in)
		yes, askErr := askConfirmation(c, fmt.Sprintf("TLS verification failed. Continue using %s? [y/n] ", option))
		if askErr != nil {
			return askErr
		}
		if !yes {
			return errors.New("login cancelled")
		}
		server[field] = true
	}
	return nil
}
