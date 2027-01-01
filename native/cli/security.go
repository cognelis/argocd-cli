package commands

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/zalando/go-keyring"
)

func credentialStores() []string {
	if runtime.GOOS == "darwin" {
		return []string{"keychain", "security", "file"}
	}
	return []string{"keychain", "file"}
}

// SecKeychainSetUserInteractionAllowed only applies to the current process.
func useSecurityTool(backend string) bool {
	return backend == "security" && os.Getenv("ARGOCD_CLI_KEYCHAIN_NO_UI") != "1"
}

var securityTool = "/usr/bin/security"

func runSecurity(input string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, securityTool, args...)
	cmd.Stdin = strings.NewReader(input)
	out, err := cmd.Output()
	if err == nil {
		return out, nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 44 {
		return nil, keyring.ErrNotFound
	}
	// The interactive tool can echo its input on failure.
	return nil, errors.New("macOS security could not access the Keychain; unlock it and approve access in an interactive session")
}

func readSecurityProfile(account string) ([]byte, error) {
	out, err := runSecurity("", "find-generic-password", "-s", productService, "-a", account, "-w")
	if err != nil {
		return nil, err
	}
	// security -w prints multiline YAML as hex, and printable single lines verbatim.
	value := strings.TrimSuffix(string(out), "\n")
	if raw, err := hex.DecodeString(value); err == nil {
		return raw, nil
	}
	return []byte(value), nil
}

func writeSecurityProfile(account string, data []byte) error {
	// Account is a path digest and a UUID. Keep the profile out of argv and the command grammar.
	line := fmt.Sprintf("add-generic-password -s %s -a %s -X %x\n", productService, account, data)
	if len(line) >= 4096 {
		// security -i splits longer lines. Use the native API for the same item.
		return productSetSecret(productService, account, string(data))
	}
	_, err := runSecurity(line, "-i")
	return err
}
