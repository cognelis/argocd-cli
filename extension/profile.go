package commands

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"sigs.k8s.io/yaml"
)

var productProfileName = regexp.MustCompile("^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$")

type productStore struct {
	Path string
}

func (s productStore) dir() string {
	return s.Path + ".profiles"
}
func (s productStore) profile(name string) (string, error) {
	if !productProfileName.MatchString(name) {
		return "", fmt.Errorf("invalid profile name %q", name)
	}
	// A digest avoids case-folding collisions on macOS and Windows.
	key := fmt.Sprintf("%x", sha256.Sum256([]byte(name)))
	return filepath.Join(s.dir(), key, "config"), nil
}

type productSelection struct {
	Current string `json:"current"`
}
func (s productStore) current() (string, error) {
	b, err := os.ReadFile(s.Path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	var state productSelection
	err = json.Unmarshal(b, &state)
	return state.Current, err
}

func productWrite(path string, b []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".pending-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(b); err != nil {
		f.Close()
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

func (s productStore) use(name string) error {
	b, err := json.Marshal(productSelection{Current: name})
	if err != nil {
		return err
	}
	return productWrite(s.Path, b)
}

type productNative struct {
	Current string `json:"current-context"`
	Contexts []map[string]any `json:"contexts"`
	Servers []map[string]any `json:"servers"`
	Users []map[string]any `json:"users"`
}

func productRead(path string) (productNative, error) {
	var cfg productNative
	info, err := os.Lstat(path)
	if err != nil {
		return cfg, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() & 0077 != 0 {
		return cfg, fmt.Errorf("expected a private regular config file: %s", path)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return cfg, err
	}
	if err := yaml.Unmarshal(b, &cfg); err != nil {
		return cfg, errors.New("invalid Argo CD config")
	}
	return cfg, nil
}

func productEntry(items []map[string]any, field, value string) (map[string]any, error) {
	var found map[string]any
	for _, row := range items {
		if row[field] == value {
			if found != nil {
				return nil, fmt.Errorf("duplicate %s entry", field)
			}
			found = row
		}
	}
	if found == nil {
		return nil, fmt.Errorf("missing %s entry %q", field, value)
	}
	return found, nil
}

func (cfg productNative) selected(context string) (productNative, error) {
	c, err := productEntry(cfg.Contexts, "name", context)
	if err != nil {
		return productNative{}, err
	}
	server, _ := c["server"].(string)
	user, _ := c["user"].(string)
	s, err := productEntry(cfg.Servers, "server", server)
	if err != nil {
		return productNative{}, err
	}
	u, err := productEntry(cfg.Users, "name", user)
	if err != nil {
		return productNative{}, err
	}
	return productNative{context, []map[string]any{c}, []map[string]any{s}, []map[string]any{u}}, nil
}

func (s productStore) add(name string, config productNative) error {
	target, err := s.profile(name)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.dir(), 0700); err != nil {
		return err
	}
	staging, err := os.MkdirTemp(s.dir(), ".pending-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(staging)
	b, err := yaml.Marshal(config)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(staging, "config"), b, 0600); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(staging, "name"), []byte(name), 0600); err != nil {
		return err
	}
	return os.Rename(staging, filepath.Dir(target))
}

type productInfo struct {
	Name string `json:"name"`
	Context string `json:"context"`
	Server string `json:"server"`
	Status string `json:"status"`
	ExpiresAt string `json:"expiresAt,omitempty"`
}

func (s productStore) info(name string) (productInfo, error) {
	item := productInfo{Name: name, Status: "unknown"}
	path, err := s.profile(name)
	if err != nil {
		return item, err
	}
	cfg, err := productRead(path)
	if err != nil {
		return item, err
	}
	cfg, err = cfg.selected(cfg.Current)
	if err != nil {
		return item, err
	}
	item.Context = cfg.Current
	item.Server, _ = cfg.Servers[0]["server"].(string)
	token, _ := cfg.Users[0]["auth-token"].(string)
	if token == "" {
		item.Status = "missing"
		return item, nil
	}
	parts := strings.Split(token, ".")
	if len(parts) == 3 {
		b, _ := base64.RawURLEncoding.DecodeString(parts[1])
		var claims struct {
			Exp int64 `json:"exp"`
		}
		if json.Unmarshal(b, &claims) == nil && claims.Exp > 0 {
			expires := time.Unix(claims.Exp, 0)
			item.ExpiresAt = expires.UTC().Format(time.RFC3339)
			item.Status = "unexpired"
			if !expires.After(time.Now()) {
				item.Status = "expired"
			}
		}
	}
	return item, nil
}

func (s productStore) remove(name string) error {
	path, err := s.profile(name)
	if err != nil {
		return err
	}
	if _, err := os.Stat(path); err != nil {
		return err
	}
	current, err := s.current()
	if err != nil {
		return err
	}
	if current == name {
		if err := s.use(""); err != nil {
			return err
		}
	}
	return os.RemoveAll(filepath.Dir(path))
}
