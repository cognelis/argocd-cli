package commands

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"

	"github.com/gofrs/flock"
	"github.com/google/uuid"
	"github.com/zalando/go-keyring"
	"sigs.k8s.io/yaml"
)

// Configs written before credential stores were introduced use the "config" file.
type productRef struct {
	Name    string `json:"name"`
	Backend string `json:"backend"`
	ID      string `json:"id"`
}
type productSelection struct {
	Current  string                `json:"current"`
	Language string                `json:"language,omitempty"`
	Backend  string                `json:"credentialStore,omitempty"`
	Profiles map[string]productRef `json:"profiles"`
	Pending  []productRef          `json:"pendingCleanup,omitempty"`
}

func (s productStore) state() (productSelection, error) {
	st, err := s.readState()
	if err != nil {
		return st, err
	}
	if !slices.Contains(credentialStores(), st.Backend) {
		return st, productConfigError{errors.New("invalid credential store")}
	}
	if st.Language != "en" && st.Language != "zh" {
		return st, productConfigError{errors.New("invalid completion language")}
	}
	if _, ok := st.Profiles[st.Current]; st.Current != "" && !ok {
		return st, productConfigError{fmt.Errorf("unknown default profile %q", st.Current)}
	}
	return st, nil
}

func (s productStore) readState() (productSelection, error) {
	var st productSelection
	b, err := os.ReadFile(s.Path)
	if err == nil {
		if err = json.Unmarshal(b, &st); err != nil {
			return st, productConfigError{errors.New("invalid profile registry")}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return st, productConfigError{err}
	}
	if st.Backend == "" {
		st.Backend = "keychain"
	}
	if st.Language == "" {
		st.Language = "en"
	}
	if st.Profiles == nil {
		st.Profiles = map[string]productRef{}
		dirs, err := os.ReadDir(s.dir())
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return st, productConfigError{err}
		}
		for _, d := range dirs {
			if !d.IsDir() || strings.HasPrefix(d.Name(), ".") {
				continue
			}
			b, err := os.ReadFile(filepath.Join(s.dir(), d.Name(), "name"))
			if err != nil {
				return st, productConfigError{err}
			}
			name := string(b)
			path, err := s.profile(name)
			if err != nil || filepath.Base(filepath.Dir(path)) != d.Name() {
				return st, productConfigError{errors.New("invalid saved profile directory")}
			}
			st.Profiles[name] = productRef{name, "file", "config"}
		}
	}
	for name, ref := range st.Profiles {
		if name != ref.Name || !productProfileName.MatchString(name) {
			return st, productConfigError{errors.New("invalid saved profile name")}
		}
	}
	return st, nil
}
func (s productStore) current() (string, error) { st, err := s.state(); return st.Current, err }
func (st productSelection) names() []string {
	names := make([]string, 0, len(st.Profiles))
	for n := range st.Profiles {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}
func (s productStore) save(st *productSelection) error {
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	return productWrite(s.Path, b)
}
func (s productStore) locked(f func(*productSelection) error) error {
	if err := os.MkdirAll(filepath.Dir(s.Path), 0700); err != nil {
		return err
	}
	lock := flock.New(s.Path+".lock", flock.SetPermissions(0600))
	if err := lock.Lock(); err != nil {
		return err
	}
	defer lock.Unlock()
	// A settings command can repair a stale selection or an invalid default backend.
	st, err := s.readState()
	if err != nil {
		return err
	}
	return f(&st)
}
func (s productStore) use(name string) error {
	return s.locked(func(st *productSelection) error {
		if _, ok := st.Profiles[name]; name != "" && !ok {
			return productConfigError{fmt.Errorf("unknown profile %q", name)}
		}
		st.Current = name
		return s.save(st)
	})
}
func (s productStore) location(r productRef) (string, error) {
	p, err := s.profile(r.Name)
	if err != nil {
		return "", err
	}
	if r.ID != "config" {
		if _, err := uuid.Parse(r.ID); err != nil {
			return "", productConfigError{errors.New("invalid credential reference")}
		}
	}
	switch r.Backend {
	case "file":
		return filepath.Join(filepath.Dir(p), r.ID), nil
	case "keychain", "security":
		if r.Backend == "security" && runtime.GOOS != "darwin" {
			return "", productConfigError{errors.New("the security credential store requires macOS")}
		}
		abs, err := filepath.Abs(s.Path)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("%x/%s", sha256.Sum256([]byte(abs)), r.ID), nil
	}
	return "", productConfigError{errors.New("invalid credential store")}
}

const productService = "argocd-cli"

var productSetSecret = keyring.Set
var productGetSecret = keyring.Get
var productDeleteSecret = keyring.Delete

func (s productStore) load(r productRef) ([]byte, error) {
	p, err := s.location(r)
	if err != nil {
		return nil, err
	}
	if useSecurityTool(r.Backend) {
		return readSecurityProfile(p)
	}
	if r.Backend != "file" {
		v, err := productGetSecret(productService, p)
		return []byte(v), err
	}
	info, err := os.Lstat(p)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || (runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0) {
		return nil, errors.New("expected a private regular profile file")
	}
	return os.ReadFile(p)
}
func (s productStore) erase(r productRef) error {
	p, err := s.location(r)
	if err != nil {
		return err
	}
	if r.Backend == "file" {
		err = os.Remove(p)
	} else if useSecurityTool(r.Backend) {
		_, err = runSecurity("", "delete-generic-password", "-s", productService, "-a", p)
	} else {
		err = productDeleteSecret(productService, p)
	}
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, keyring.ErrNotFound) {
		return nil
	}
	return err
}
func (s productStore) stage(name, backend string, b []byte) (productRef, error) {
	r := productRef{name, backend, uuid.NewString()}
	p, err := s.location(r)
	if err != nil {
		return r, err
	}
	if useSecurityTool(backend) {
		err = writeSecurityProfile(p, b)
	} else if backend != "file" {
		err = productSetSecret(productService, p, string(b))
	} else {
		err = productWrite(p, b)
	}
	if err != nil {
		return r, err
	}
	v, err := s.load(r)
	if err != nil || !bytes.Equal(v, b) {
		return r, errors.Join(errors.New("credential read-back failed"), s.erase(r))
	}
	return r, nil
}
func (s productStore) cleanup(st *productSelection) error {
	if len(st.Pending) == 0 {
		return nil
	}
	var pending []productRef
	for _, r := range st.Pending {
		if err := s.erase(r); err != nil {
			pending = append(pending, r)
		}
	}
	st.Pending = pending
	if err := s.save(st); err != nil {
		return err
	}
	if len(pending) > 0 {
		return errors.New("credential cleanup pending; retry config set credential-store with --migrate")
	}
	return nil
}

// Publish all verified copies in one registry replacement before deleting any source.
func (s productStore) commit(st *productSelection, staged []productRef) error {
	if err := s.save(st); err != nil {
		return errors.Join(err, s.discard(staged))
	}
	return s.cleanup(st)
}
func (s productStore) discard(staged []productRef) error {
	var err error
	for _, r := range staged {
		err = errors.Join(err, s.erase(r))
	}
	return err
}
func (s productStore) migrate(backend string, migrate bool) (int, error) {
	moved := 0
	err := s.locked(func(st *productSelection) error {
		var staged []productRef
		st.Backend = backend
		if migrate {
			for _, name := range st.names() {
				old := st.Profiles[name]
				if old.Backend == backend {
					continue
				}
				// Switching access methods preserves the same Keychain item and its permissions.
				if (old.Backend == "security" && backend == "keychain") || (old.Backend == "keychain" && backend == "security") {
					old.Backend = backend
					st.Profiles[name] = old
					continue
				}
				b, err := s.load(old)
				if err != nil {
					return errors.Join(productConfigError{err}, s.discard(staged))
				}
				next, err := s.stage(name, backend, b)
				if err != nil {
					return errors.Join(err, s.discard(staged))
				}
				staged = append(staged, next)
				st.Pending = append(st.Pending, old)
				st.Profiles[name] = next
			}
		}
		moved = len(staged)
		return s.commit(st, staged)
	})
	return moved, err
}
func (s productStore) read(name string) (productRef, []byte, error) {
	var r productRef
	var data []byte
	err := s.locked(func(st *productSelection) error {
		var ok bool
		r, ok = st.Profiles[name]
		if !ok || r.Name != name {
			return productConfigError{fmt.Errorf("unknown profile %q", name)}
		}
		var err error
		data, err = s.load(r)
		if err != nil {
			return productConfigError{err}
		}
		return nil
	})
	return r, data, err
}
func (s productStore) put(name string, cfg any, previous *productRef, activate bool, lang string) error {
	if _, err := s.profile(name); err != nil {
		return err
	}
	b, err := yaml.Marshal(cfg)
	if err != nil {
		return err
	}
	return s.locked(func(st *productSelection) error {
		old, ok := st.Profiles[name]
		backend := st.Backend
		if previous == nil && ok {
			return productUsage(fmt.Sprintf("profile %q already exists", name))
		}
		if previous != nil {
			if !ok || old != *previous {
				return errors.New("profile changed; retry")
			}
			backend = old.Backend
			st.Pending = append(st.Pending, old)
		}
		next, err := s.stage(name, backend, b)
		if err != nil {
			return err
		}
		st.Profiles[name] = next
		if activate {
			st.Current = name
		}
		if lang != "" {
			st.Language = lang
		}
		return s.commit(st, []productRef{next})
	})
}
func (s productStore) add(name string, cfg productNative) error {
	return s.put(name, cfg, nil, false, "")
}
func (s productStore) remove(name string) error {
	return s.locked(func(st *productSelection) error {
		r, ok := st.Profiles[name]
		if !ok {
			return productConfigError{fmt.Errorf("unknown profile %q", name)}
		}
		delete(st.Profiles, name)
		if st.Current == name {
			st.Current = ""
		}
		st.Pending = append(st.Pending, r)
		return s.commit(st, nil)
	})
}
