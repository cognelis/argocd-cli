package commands

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync/atomic"

	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"github.com/cognelis/argocd-cli/native/api"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	jose "github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
)

func TestOIDCSession(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: key}, new(jose.SignerOptions).WithHeader("kid", "fixture"))
	if err != nil {
		t.Fatal(err)
	}
	var issuer string
	nonce, verifier, refresh, code := rand.Text(), rand.Text(), rand.Text(), rand.Text()
	sign := func(nonce, sub string) string {
		t.Helper()
		raw, err := jwt.Signed(signer).Claims(map[string]any{"iss": issuer, "aud": "cli", "sub": sub, "nonce": nonce, "iat": time.Now().Unix(), "exp": time.Now().Add(time.Hour).Unix()}).Serialize()
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	var implicit atomic.Bool
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/session/userinfo", func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
			w.WriteHeader(401)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"loggedIn": true, "username": "one", "iss": issuer})
	})
	mux.HandleFunc("GET /api/version", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{"Version":"v3"}`)) })
	mux.HandleFunc("GET /api/v1/settings", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"oidcConfig": map[string]any{"issuer": issuer, "clientID": "web", "cliClientID": "cli", "idTokenClaims": map[string]any{"groups": map[string]bool{"essential": true}}}})
	})
	mux.HandleFunc("GET /.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		types := []string{"code"}
		if implicit.Load() {
			types = []string{"id_token"}
		}
		json.NewEncoder(w).Encode(map[string]any{"issuer": issuer, "authorization_endpoint": issuer + "/auth", "token_endpoint": issuer + "/token", "jwks_uri": issuer + "/keys", "response_types_supported": types, "scopes_supported": []string{"openid", "offline_access"}})
	})
	mux.HandleFunc("GET /keys", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey, KeyID: "fixture", Algorithm: "RS256", Use: "sig"}}})
	})
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		switch r.FormValue("grant_type") {
		case "authorization_code":
			if r.FormValue("code_verifier") != verifier || r.FormValue("code") != code {
				w.WriteHeader(400)
				return
			}
		case "refresh_token":
			if r.FormValue("refresh_token") != refresh {
				w.WriteHeader(400)
				return
			}
		default:
			w.WriteHeader(400)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"access_token": rand.Text(), "token_type": "Bearer", "id_token": sign(nonce, "one"), "refresh_token": refresh})
	})
	srv := httptest.NewTLSServer(mux)
	defer srv.Close()
	issuer = srv.URL
	c, err := api.New(api.Server{Address: strings.TrimPrefix(srv.URL, "https://"), CA: base64.StdEncoding.EncodeToString(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}))})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	ctx := t.Context()
	if _, err := c.OIDC(ctx, "https://unrelated.invalid"); err == nil {
		t.Fatal("accepted a changed issuer")
	}
	o, err := c.OIDC(ctx, issuer)
	if err != nil {
		t.Fatal(err)
	}
	defer o.Close()
	auth, err := url.Parse(o.AuthorizationURL("http://localhost/auth/callback", "state", nonce, verifier))
	if err != nil {
		t.Fatal(err)
	}
	q := auth.Query()
	digest := sha256.Sum256([]byte(verifier))
	if q.Get("client_id") != "cli" || q.Get("code_challenge") != base64.RawURLEncoding.EncodeToString(digest[:]) || q.Get("code_challenge_method") != "S256" || q.Get("nonce") != nonce || !slices.Contains(strings.Fields(q.Get("scope")), "offline_access") || !strings.Contains(q.Get("claims"), "groups") {
		t.Fatal("invalid OAuth request")
	}
	if id, rt, err := o.Complete(ctx, code, "", verifier, nonce); err != nil || id == "" || rt != refresh {
		t.Fatal("code exchange did not return verified identity", err)
	}
	if _, _, err := o.Complete(ctx, code, "", verifier, "other"); err == nil {
		t.Fatal("accepted wrong nonce")
	}
	if id, rt, err := o.Refresh(ctx, refresh, "one"); err != nil || id == "" || rt != refresh {
		t.Fatal("refresh failed", err)
	}
	if _, _, err := o.Refresh(ctx, refresh, "two"); err == nil {
		t.Fatal("refresh switched subject")
	}
	implicit.Store(true)
	local := t.TempDir()
	t.Setenv("ARGOCD_CLI_CONFIG", filepath.Join(local, "registry"))
	ca := filepath.Join(local, "server.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(local, "upstream", "config")
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cli := NewRoot()
	reader, writer := io.Pipe()
	cli.SetOut(writer)
	cli.SetErr(io.Discard)
	cli.SetArgs([]string{"--config", path, "login", strings.TrimPrefix(issuer, "https://"), "--name", "sso", "--sso", "--sso-port", "0", "--sso-launch-browser=false", "--server-crt", ca})
	finished := make(chan error, 1)
	go func() { err := cli.ExecuteContext(ctx); writer.CloseWithError(err); finished <- err }()
	lines := bufio.NewReader(reader)
	first, err := lines.ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	addr, err := url.Parse(strings.TrimSpace(strings.TrimPrefix(first, "Open this URL to authenticate: ")))
	if err != nil {
		t.Fatal("malformed authorization URL")
	}
	q = addr.Query()
	if q.Get("response_type") != "id_token" || q.Get("nonce") == "" {
		t.Fatal("invalid implicit flow")
	}
	// A callback with the wrong state must leave the real sign-in attempt usable.
	resp, err := http.Get(q.Get("redirect_uri") + "?state=wrong")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 400 {
		t.Fatal("unexpected status after mismatched state")
	}
	result := make(chan error, 1)
	go func() {
		resp, err := http.PostForm(q.Get("redirect_uri"), url.Values{"id_token": {sign(q.Get("nonce"), "one")}, "state": {q.Get("state")}})
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode != 200 {
				err = fmt.Errorf("callback status %d", resp.StatusCode)
			}
		}
		result <- err
	}()
	output, err := io.ReadAll(lines)
	if err != nil || strings.Contains(string(output), "eyJ") || !strings.Contains(string(output), "Context 'sso' updated") {
		t.Fatal("unexpected login result", err)
	}
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	if err := <-finished; err != nil {
		t.Fatal(err)
	}
	session, err := readLocalSessionFile(path, false)
	if err != nil || session.config.Current != "sso" {
		t.Fatal("SSO context not saved", err)
	}
	// Exercise file-backed refresh with a prior expired ID and the originally saved context.
	expired, err := jwt.Signed(signer).Claims(map[string]any{"iss": issuer, "sub": "one", "aud": "cli", "exp": time.Now().Add(-time.Hour).Unix()}).Serialize()
	if err != nil {
		t.Fatal(err)
	}
	session.config.Users[0]["auth-token"] = expired
	session.config.Users[0]["refresh-token"] = refresh
	if err := session.save(session.config); err != nil {
		t.Fatal(err)
	}
	next, err := renewingFileBinding(ctx, path, "sso")
	if err != nil || next.Users[0]["auth-token"] == expired || next.Users[0]["refresh-token"] != refresh {
		t.Fatal("could not persist OIDC renewal", err)
	}
}
