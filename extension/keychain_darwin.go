//go:build darwin && cgo

package commands

import (
	"errors"

	"github.com/keybase/go-keychain"
	"github.com/zalando/go-keyring"
)

// Security.framework accepts long SSO sessions without putting them in command arguments.
func init() {
	productSetSecret = func(service, account, value string) error {
		item := keychain.NewGenericPassword(service, account, service, []byte(value), "")
		return keychain.AddItem(item)
	}
	productGetSecret = func(service, account string) (string, error) {
		data, err := keychain.GetGenericPassword(service, account, service, "")
		if data == nil && err == nil {
			return "", keyring.ErrNotFound
		}
		return string(data), err
	}
	productDeleteSecret = func(service, account string) error {
		err := keychain.DeleteGenericPasswordItem(service, account)
		if errors.Is(err, keychain.ErrorItemNotFound) {
			return keyring.ErrNotFound
		}
		return err
	}
}
