package commands

import (
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/cognelis/argocd-cli/native/api"
	"github.com/spf13/cobra"
	"golang.org/x/oauth2"
)

func nativeBrowserLogin(c *cobra.Command, client *api.Client, oldIssuer string) (string, string, error) {
	provider, err := client.OIDC(c.Context(), oldIssuer)
	if err != nil {
		return "", "", err
	}
	defer provider.Close()
	port, _ := c.Flags().GetInt("sso-port")
	if port < 0 || port > 65535 {
		return "", "", errors.New("invalid SSO port")
	}
	listener, err := net.Listen("tcp", net.JoinHostPort("localhost", strconv.Itoa(port)))
	if err != nil {
		return "", "", err
	}
	defer listener.Close()
	callback, _ := c.Flags().GetString("callback")
	if callback == "" {
		callback = fmt.Sprintf("http://localhost:%d", listener.Addr().(*net.TCPAddr).Port)
	}
	u, err := url.Parse(callback)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "localhost" || net.ParseIP(u.Hostname()).IsLoopback()))) {
		return "", "", errors.New("invalid OAuth callback URL")
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/auth/callback"
	state, nonce, verifier := rand.Text(), rand.Text(), oauth2.GenerateVerifier()
	address := provider.AuthorizationURL(u.String(), state, nonce, verifier)
	type result struct {
		id, refresh string
		err         error
	}
	done := make(chan result, 1)
	var accepting atomic.Bool
	mux := http.NewServeMux()
	mux.HandleFunc(u.Path, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		if r.Method != http.MethodGet && r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 128<<10)
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Invalid callback", 400)
			return
		}
		if r.Method == http.MethodGet && len(r.Form) == 0 {
			// An implicit-flow token is in the URL fragment. POST it back without putting it in the request URL.
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			fmt.Fprint(w, `<body><script>const f=document.createElement("form");f.method="post";const p=new URLSearchParams(location.hash.substring(1));history.replaceState(null,"",location.pathname);for(const [k,v] of p){const i=document.createElement("input");i.type="hidden";i.name=k;i.value=v;f.appendChild(i)}document.body.appendChild(f);f.submit()</script>`)
			return
		}
		if subtle.ConstantTimeCompare([]byte(r.Form.Get("state")), []byte(state)) != 1 {
			http.Error(w, "Invalid OAuth state", 400)
			return
		}
		if !accepting.CompareAndSwap(false, true) {
			http.Error(w, "Callback already received", 409)
			return
		}
		var result result
		if r.Form.Get("error") != "" {
			result.err = errors.New("OIDC authorization was declined")
		} else {
			result.id, result.refresh, result.err = provider.Complete(c.Context(), r.Form.Get("code"), r.Form.Get("id_token"), verifier, nonce)
		}
		if result.err != nil {
			http.Error(w, "Authentication failed. Return to the CLI.", 400)
		} else {
			fmt.Fprintln(w, "Authentication successful. You can close this window.")
		}
		_ = http.NewResponseController(w).Flush()
		done <- result
	})
	server := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, MaxHeaderBytes: 128 << 10}
	go func() {
		if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			select {
			case done <- result{err: err}:
			default:
			}
		}
	}()
	defer server.Close()
	fmt.Fprintln(c.OutOrStdout(), "Open this URL to authenticate:", address)
	if launch, _ := c.Flags().GetBool("sso-launch-browser"); launch {
		opener := "xdg-open"
		if runtime.GOOS == "darwin" {
			opener = "open"
		}
		if err := exec.CommandContext(c.Context(), opener, address).Run(); err != nil {
			fmt.Fprintln(c.ErrOrStderr(), "Open the URL above in your browser to continue.")
		}
	}
	select {
	case <-c.Context().Done():
		return "", "", c.Context().Err()
	case result := <-done:
		return result.id, result.refresh, result.err
	}
}
