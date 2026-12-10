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

func productStageFile(path string, b []byte) (string, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return "", err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".pending-")
	if err != nil {
		return "", err
	}
	_, writeErr := f.Write(b)
	err = errors.Join(writeErr, f.Close())
	if err != nil {
		os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}
func productWrite(path string, b []byte) error {
	tmp, err := productStageFile(path, b)
	if err != nil {
		return err
	}
	defer os.Remove(tmp)
	return os.Rename(tmp, path)
}

type productLogin struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

type productNative struct {
	Login          *productLogin    `json:"password-login,omitempty"`
	PromptsEnabled bool             `json:"prompts-enabled,omitempty"`
	Current        string           `json:"current-context"`
	Contexts       []map[string]any `json:"contexts"`
	Servers        []map[string]any `json:"servers"`
	Users          []map[string]any `json:"users"`
}

func productEntry(items []map[string]any, field, value string) (map[string]any, error) {
	var found map[string]any
	for _, row := range items {
		if row[field] == value {
			if found != nil {
				return nil, productConfigError{fmt.Errorf("duplicate %s entry", field)}
			}
			found = row
		}
	}
	if found == nil {
		return nil, productConfigError{fmt.Errorf("missing %s entry %q", field, value)}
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
	cfg.Contexts, cfg.Servers, cfg.Users = []map[string]any{c}, []map[string]any{s}, []map[string]any{u}
	if context != cfg.Current {
		cfg.Login = nil
	}
	cfg.Current = context
	return cfg, nil
}

type productInfo struct {
	Name      string `json:"name"`
	Source    string `json:"credentialStore"`
	Context   string `json:"context"`
	Server    string `json:"server"`
	Status    string `json:"status"`
	AutoRenew bool   `json:"autoRenew,omitempty"`
	ExpiresAt string `json:"expiresAt,omitempty"`
}

func (s productStore) readConfig(name string) (productRef, productNative, error) {
	ref, body, err := s.read(name)
	var cfg productNative
	if err == nil && yaml.Unmarshal(body, &cfg) != nil {
		err = productConfigError{errors.New("invalid profile configuration")}
	}
	return ref, cfg, err
}

func (s productStore) info(name string) (productInfo, error) {
	item := productInfo{Name: name, Status: "unknown"}
	ref, cfg, err := s.readConfig(name)
	item.Source = ref.Backend
	if err != nil {
		return item, err
	}
	if cfg.Current == "" {
		item.Status = "missing"
		return item, nil
	}
	cfg, err = cfg.selected(cfg.Current)
	if err != nil {
		return item, err
	}
	item.Context = cfg.Current
	item.Server, _ = cfg.Servers[0]["server"].(string)
	item.AutoRenew = cfg.Login != nil
	token, _ := cfg.Users[0]["auth-token"].(string)
	if token == "" {
		item.Status = "missing"
		return item, nil
	}
	if expires := productExpiry(token); !expires.IsZero() {
		item.ExpiresAt = expires.UTC().Format(time.RFC3339)
		item.Status = "unexpired"
		if !expires.After(time.Now()) {
			item.Status = "expired"
		}
	}
	return item, nil
}

// Claims are used for display and expiration hints. The server authenticates the token.
func readTokenClaims(token string, out any) bool {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return false
	}
	b, err := base64.RawURLEncoding.DecodeString(parts[1])
	return err == nil && json.Unmarshal(b, out) == nil
}
func productExpiry(token string) time.Time {
	var claims struct{ Exp int64 }
	if readTokenClaims(token, &claims) && claims.Exp > 0 {
		return time.Unix(claims.Exp, 0)
	}
	return time.Time{}
}
