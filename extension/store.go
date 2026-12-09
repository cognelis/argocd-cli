package commands

import (
	"errors"
	argocdclient "github.com/argoproj/argo-cd/v3/pkg/apiclient"
	"github.com/argoproj/argo-cd/v3/util/localconfig"
	"sigs.k8s.io/yaml"
	"sync"
)

type productSavedConfig struct {
	localconfig.LocalConfig
	Login *productLogin `json:"password-login,omitempty"`
}

func (s productStore) bindNative(name string, nativeAuth bool, opts *argocdclient.ClientOptions, renew func() error) error {
	path, err := s.profile(name)
	if err != nil {
		return err
	}
	var revision productRef
	var saved *productLogin
	var current *localconfig.Context
	var mu sync.Mutex
	localconfig.ProfilePath = path
	localconfig.ProfileRead = func() (*localconfig.LocalConfig, error) {
		mu.Lock()
		defer mu.Unlock()
		ref, b, err := s.read(name)
		if err != nil {
			return nil, err
		}
		var cfg productSavedConfig
		if err := yaml.Unmarshal(b, &cfg); err != nil {
			return nil, errors.New("invalid profile configuration")
		}
		if err := localconfig.ValidateLocalConfig(cfg.LocalConfig); err != nil {
			return nil, err
		}
		saved = cfg.Login
		if saved != nil && !nativeAuth {
			current, err = cfg.ResolveContext(cfg.CurrentContext)
			if err != nil {
				return nil, err
			}
		}
		revision = ref
		return &cfg.LocalConfig, nil
	}
	localconfig.ProfileWrite = func(cfg localconfig.LocalConfig) error {
		mu.Lock()
		defer mu.Unlock()
		if saved != nil && !nativeAuth {
			next, err := cfg.ResolveContext(cfg.CurrentContext)
			if err == nil && *next == *current {
				return s.put(name, productSavedConfig{cfg, saved}, &revision, false, "")
			}
		}
		return s.put(name, cfg, &revision, false, "")
	}
	_, err = localconfig.ProfileRead()
	if err == nil && current != nil {
		token := current.User.AuthToken
		opts.BeforeConnect = func() error {
			if productSessionDue(token) {
				return renew()
			}
			return nil
		}
	}
	return err
}
