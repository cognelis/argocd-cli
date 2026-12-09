package commands

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestProductProfiles(t *testing.T) {
	store := productStore{Path: filepath.Join(t.TempDir(), "registry")}
	token := "header." + base64.RawURLEncoding.EncodeToString([]byte(`{"exp":12}`)) + ".sig"
	cfg := productNative{
		Current: "prod",
		Contexts: []map[string]any{{"name": "test", "server": "test.invalid", "user": "a"}, {"name": "prod", "server": "prod.invalid", "user": "b"}},
		Servers: []map[string]any{{"server": "test.invalid"}, {"server": "prod.invalid"}},
		Users: []map[string]any{{"name": "a", "auth-token": token}, {"name": "b", "auth-token": "prod-only"}},
	}
	single, err := cfg.selected("test")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.add("test", single); err != nil {
		t.Fatal(err)
	}
	if err := store.add("test", single); err == nil {
		t.Fatal("duplicate overwrote profile")
	}
	if name, err := store.current(); err != nil || name != "" {
		t.Fatal("creation changed default", name, err)
	}
	if err := store.use("test"); err != nil {
		t.Fatal(err)
	}
	if name, err := store.current(); err != nil || name != "test" {
		t.Fatal(name, err)
	}
	info, err := store.info("test")
	if err != nil || info.Status != "expired" || info.Server != "test.invalid" {
		t.Fatal(info, err)
	}
	path, _ := store.profile("test")
	b, err := os.ReadFile(path)
	if err != nil || strings.Contains(string(b), "prod") {
		t.Fatal("cross-profile credential", err)
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := store.info("test"); err == nil {
		t.Fatal("accepted public config")
	}
	for _, name := range []string{"../prod", "", ".hidden", strings.Repeat("x", 65)} {
		if _, err := store.profile(name); err == nil {
			t.Fatal(name)
		}
	}
}

func TestProductFreshProfile(t *testing.T) {
	cfg, err := productNewConfig("test", "https://cd.example.org:8443/argo/")
	if err != nil { t.Fatal(err) }
	if cfg.Current != "test" || cfg.Servers[0]["server"] != "cd.example.org:8443" || cfg.Servers[0]["grpc-web-root-path"] != "/argo" {
		t.Fatal("incorrect new profile", cfg)
	}
	if _, exists := cfg.Users[0]["auth-token"]; exists { t.Fatal("unexpected saved token") }
	if _, err := productNewConfig("test", "http://cd.example.org"); err == nil { t.Fatal("accepted plaintext URL") }
	token, err := productToken(strings.NewReader("sample\r\n"))
	if err != nil || token != "sample" { t.Fatal("stdin token parsing") }
	if _, err := productToken(strings.NewReader("")); err == nil { t.Fatal("accepted empty token") }
}
