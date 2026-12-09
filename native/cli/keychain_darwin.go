//go:build darwin && cgo

package commands

/*
#cgo LDFLAGS: -framework Security
#include <Security/Security.h>
#pragma clang diagnostic ignored "-Wdeprecated-declarations"
static OSStatus disableKeychainUI(void) { return SecKeychainSetUserInteractionAllowed(false); }
*/
import "C"

import (
	"errors"
	"os"

	"github.com/keybase/go-keychain"
	"github.com/zalando/go-keyring"
)

// Security.framework accepts long SSO sessions without putting them in command arguments.
func init() {
	if os.Getenv("ARGOCD_CLI_KEYCHAIN_NO_UI") == "1" && C.disableKeychainUI() != 0 {
		err := errors.New("could not disable macOS Keychain interaction")
		productGetSecret = func(string, string) (string, error) { return "", err }
		productSetSecret = func(string, string, string) error { return err }
		productDeleteSecret = func(string, string) error { return err }
		return
	}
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
