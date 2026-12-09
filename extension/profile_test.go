package commands

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/zalando/go-keyring"
	"sigs.k8s.io/yaml"
)

func TestProductProfiles(t *testing.T) {
	store := productStore{Path: filepath.Join(t.TempDir(), "registry")}
	if _, err := store.migrate("file", false); err != nil {
		t.Fatal(err)
	}
	token := "header." + base64.RawURLEncoding.EncodeToString([]byte(`{"exp":12}`)) + ".sig"
	cfg := productNative{
		Current:  "prod",
		Contexts: []map[string]any{{"name": "test", "server": "test.invalid", "user": "a"}, {"name": "prod", "server": "prod.invalid", "user": "b"}},
		Servers:  []map[string]any{{"server": "test.invalid"}, {"server": "prod.invalid"}},
		Users:    []map[string]any{{"name": "a", "auth-token": token}, {"name": "b", "auth-token": "prod-only"}},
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
	ref, _, err := store.read("test")
	if err != nil {
		t.Fatal(err)
	}
	path, _ := store.location(ref)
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
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Current != "test" || cfg.Servers[0]["server"] != "cd.example.org:8443" || cfg.Servers[0]["grpc-web-root-path"] != "/argo" {
		t.Fatal("incorrect new profile", cfg)
	}
	if _, exists := cfg.Users[0]["auth-token"]; exists {
		t.Fatal("unexpected saved token")
	}
	if _, err := productNewConfig("test", "http://cd.example.org"); err == nil {
		t.Fatal("accepted plaintext URL")
	}
	token, err := productToken(strings.NewReader("sample\r\n"))
	if err != nil || token != "sample" {
		t.Fatal("stdin token parsing")
	}
	if _, err := productToken(strings.NewReader("")); err == nil {
		t.Fatal("accepted empty token")
	}
}

func TestProductMigration(t *testing.T) {
	keyring.MockInit()
	set, get, del := productSetSecret, productGetSecret, productDeleteSecret
	t.Cleanup(func() { productSetSecret, productGetSecret, productDeleteSecret = set, get, del })
	productSetSecret, productGetSecret, productDeleteSecret = keyring.Set, keyring.Get, keyring.Delete
	dir := t.TempDir()
	s := productStore{Path: filepath.Join(dir, "registry")}
	// A pre-0.1 registry has no backend metadata and its configs live next to name files.
	for _, n := range []string{"a", "b"} {
		p, err := s.profile(n)
		require.NoError(t, err)
		cfg, err := productNewConfig(n, "https://"+n+".invalid")
		require.NoError(t, err)
		cfg.Users[0]["auth-token"] = rand.Text()
		body, err := yaml.Marshal(cfg)
		require.NoError(t, err)
		require.NoError(t, productWrite(p, body))
		require.NoError(t, productWrite(filepath.Join(filepath.Dir(p), "name"), []byte(n)))
	}
	require.NoError(t, productWrite(s.Path, []byte(`{"current":"a"}`)))
	old, expected, err := s.read("a")
	require.NoError(t, err)
	n := 0
	var staged string
	productSetSecret = func(service, user, pass string) error {
		n++
		if n == 2 {
			return errors.New("unavailable")
		}
		staged = user
		return keyring.Set(service, user, pass)
	}
	_, err = s.migrate("keychain", true)
	require.Error(t, err)
	_, err = keyring.Get(productService, staged)
	require.ErrorIs(t, err, keyring.ErrNotFound)
	ref, b, err := s.read("a")
	require.NoError(t, err)
	require.Equal(t, old, ref)
	require.True(t, bytes.Equal(expected, b))
	productSetSecret = keyring.Set
	count, err := s.migrate("keychain", true)
	require.NoError(t, err)
	require.Equal(t, 2, count)
	p, _ := s.location(old)
	_, err = os.Stat(p)
	require.ErrorIs(t, err, os.ErrNotExist)
	ref, b, err = s.read("a")
	require.NoError(t, err)
	require.Equal(t, "keychain", ref.Backend)
	require.True(t, bytes.Equal(expected, b))
	other := productStore{Path: filepath.Join(dir, "other")}
	_, err = other.load(ref)
	require.ErrorIs(t, err, keyring.ErrNotFound)
	productDeleteSecret = func(string, string) error { return errors.New("busy") }
	_, err = s.migrate("file", true)
	require.Error(t, err)
	ref, b, err = s.read("a")
	require.NoError(t, err)
	require.Equal(t, "file", ref.Backend)
	require.True(t, bytes.Equal(expected, b))
	productDeleteSecret = keyring.Delete
	count, err = s.migrate("file", true)
	require.NoError(t, err)
	require.Zero(t, count)
	st, err := s.state()
	require.NoError(t, err)
	require.Empty(t, st.Pending)
	require.Equal(t, "a", st.Current)
}
