package commands

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestStandaloneApplications(t *testing.T) {
	secrets := map[string]string{rand.Text(): "one", rand.Text(): "two"}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/version", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{"Version":"v3"}`)) })
	mux.HandleFunc("GET /api/v1/session/userinfo", func(w http.ResponseWriter, r *http.Request) {
		name := secrets[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")]
		if name == "" {
			w.WriteHeader(401)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"loggedIn": true, "username": name})
	})
	mux.HandleFunc("GET /api/v1/applications", func(w http.ResponseWriter, r *http.Request) {
		name := secrets[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")]
		if name == "" || r.URL.Query().Get("selector") != "team=demo" || r.URL.Query().Get("appNamespace") != "delivery" {
			w.WriteHeader(403)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"items": []any{
			map[string]any{"metadata": map[string]string{"name": name, "namespace": "delivery"}, "serverExtension": int64(9007199254740993), "spec": map[string]any{"sources": []any{map[string]string{"repoURL": "https://repo.invalid", "path": "apps"}}, "destination": map[string]string{"name": "cluster"}}},
			map[string]any{"metadata": map[string]string{"name": "other"}, "spec": map[string]string{"project": "other"}},
		}})
	})
	var issued, deleted atomic.Int32
	created := rand.Text()
	mux.HandleFunc("POST /api/v1/account/{name}/token", func(w http.ResponseWriter, r *http.Request) {
		var b struct {
			Name, ID  string
			ExpiresIn int64
		}
		name := secrets[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")]
		if json.NewDecoder(r.Body).Decode(&b) != nil || name != "one" || r.PathValue("name") != name || b.Name != name || b.ID != "job" || b.ExpiresIn != 86400 {
			w.WriteHeader(400)
			return
		}
		issued.Add(1)
		json.NewEncoder(w).Encode(map[string]string{"token": created})
	})
	mux.HandleFunc("DELETE /api/v1/account/one/token/job", func(w http.ResponseWriter, r *http.Request) {
		if secrets[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")] != "one" {
			w.WriteHeader(403)
			return
		}
		deleted.Add(1)
		w.WriteHeader(204)
	})
	srv := httptest.NewTLSServer(mux)
	defer srv.Close()
	dir := t.TempDir()
	ca := filepath.Join(dir, "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ARGOCD_CLI_CONFIG", filepath.Join(dir, "registry"))
	t.Setenv("ARGOCD_AUTH_TOKEN", rand.Text())
	run := func(in string, args ...string) string {
		t.Helper()
		root := NewRoot()
		var out, stdio bytes.Buffer
		root.SetOut(&out)
		root.SetErr(&stdio)
		root.SetIn(strings.NewReader(in))
		root.SetArgs(args)
		if err := root.Execute(); err != nil {
			t.Fatal(args[0], err)
		}
		if stdio.Len() != 0 {
			t.Fatal(args[0], "unexpected stderr")
		}
		return out.String()
	}
	run("", "config", "set", "credential-store", "file", "--allow-plaintext")
	for token, name := range secrets {
		run(token+"\n", "--profile", name, "init", "--url", srv.URL, "--server-crt", ca, "--token-stdin", "--skill-target", "none")
	}
	if got := run("", "--profile", "one", "account", "generate-token", "--id", "job", "--expires-in", "1d"); strings.TrimSpace(got) != created {
		t.Fatal("invalid token output")
	}
	run("n\n", "--profile", "one", "--prompts-enabled", "account", "delete-token", "job")
	if deleted.Load() != 0 {
		t.Fatal("deleted token after declining")
	}
	run("", "--profile", "one", "account", "delete-token", "job")
	if issued.Load() != 1 || deleted.Load() != 1 {
		t.Fatal("token write count mismatch")
	}
	for _, name := range []string{"one", "two"} {
		args := []string{"--profile", name, "app", "list", "-N", "delivery", "-l", "team=demo", "-p", "default", "-P", "apps", "-c", "cluster", "-r", "https://repo.invalid"}
		if got := run("", append(args, "-o", "name")...); got != "delivery/"+name+"\n" {
			t.Fatal("wrong profile or filtering", got)
		}
		if got := run("", append(args, "-o", "json")...); !strings.Contains(got, "9007199254740993") || strings.Contains(got, `"other"`) {
			t.Fatal("lost original API fields or mixed profiles")
		}
	}
	store := productStore{Path: os.Getenv("ARGOCD_CLI_CONFIG")}
	_, cfg, err := store.readConfig("two")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(dir, "upstream-config")
	if err := os.WriteFile(config, raw, 0600); err != nil {
		t.Fatal(err)
	}
	run("", "profile", "use", "one")
	t.Setenv("ARGOCD_AUTH_TOKEN", "")
	if got := run("", "--config", config, "account", "get-user-info", "-o", "json"); !strings.Contains(got, `"username": "two"`) {
		t.Fatal("explicit config must win over current profile")
	}
	for token, name := range secrets {
		t.Setenv("ARGOCD_AUTH_TOKEN", token)
		if got := run("", "--config", filepath.Join(dir, "empty"), "--server", srv.Listener.Addr().String(), "--server-crt", ca, "account", "get-user-info", "-o", "json"); !strings.Contains(got, `"username": "`+name+`"`) {
			t.Fatal("raw server or token selection failed")
		}
		if got := run("", "--help"); strings.Contains(got, token) {
			t.Fatal("credential in help")
		}
	}
}

func TestTokenCheckReadsCredentialOnce(t *testing.T) {
	read, write := productGetSecret, productSetSecret
	defer func() { productGetSecret, productSetSecret = read, write }()
	secrets := map[string]string{}
	reads := 0
	productSetSecret = func(service, id, value string) error { secrets[id] = value; return nil }
	productGetSecret = func(service, id string) (string, error) { reads++; return secrets[id], nil }
	token := rand.Text()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/session/userinfo" || r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(403)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"username": "test", "loggedIn": true})
	}))
	defer srv.Close()
	cfg, err := productNewConfig("test", strings.Replace(srv.URL, "http://", "https://", 1))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Servers[0]["plain-text"] = true
	cfg.Users[0]["auth-token"] = token
	path := filepath.Join(t.TempDir(), "registry")
	t.Setenv("ARGOCD_CLI_CONFIG", path)
	s := productStore{Path: path}
	if err := s.add("test", cfg); err != nil {
		t.Fatal(err)
	}
	reads = 0
	root := NewRoot()
	var out, stderr bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&stderr)
	root.SetArgs([]string{"--profile", "test", "auth", "check", "--raw"})
	if err := root.Execute(); err != nil || !json.Valid(out.Bytes()) || stderr.Len() != 0 || reads != 1 {
		t.Fatalf("token check read credential %d times, stderr %d bytes, error %v", reads, stderr.Len(), err)
	}
}
