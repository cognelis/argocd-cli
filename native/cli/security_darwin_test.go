package commands

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zalando/go-keyring"
)

func TestSecurityProfile(t *testing.T) {
	t.Setenv("ARGOCD_CLI_KEYCHAIN_NO_UI", "")
	dir := t.TempDir()
	store := productStore{Path: filepath.Join(dir, "registry")}
	oldTool, write, read := securityTool, productSetSecret, productGetSecret
	t.Cleanup(func() { securityTool, productSetSecret, productGetSecret = oldTool, write, read })
	securityTool = filepath.Join(dir, "security")
	const script = `#!/usr/bin/env python3
import pathlib, sys
args = sys.argv[1:]
if args == ["-i"]:
    line = sys.stdin.buffer.read()
    assert len(line) < 4096 and line.count(b"\n") == 1
    args = line.decode("ascii").split()
assert args[1:4] == ["-s", "argocd-cli", "-a"]
path = pathlib.Path(__file__).parent / args[4].replace("/", "_")
if args[0] == "add-generic-password":
    assert sys.argv[1:] == ["-i"] and args[5] == "-X"
    path.write_bytes(bytes.fromhex(args[6]))
elif not path.exists(): sys.exit(44)
elif args[0] == "find-generic-password":
    assert args[5:] == ["-w"]
    print(path.read_bytes().hex())
elif args[0] == "delete-generic-password": path.unlink()
else: sys.exit(1)
`
	if err := os.WriteFile(securityTool, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	fromNative := func(s, account string) string {
		if s != productService {
			t.Fatal("unexpected service")
		}
		return filepath.Join(dir, strings.ReplaceAll(account, "/", "_"))
	}
	productSetSecret = func(s, a, v string) error { return os.WriteFile(fromNative(s, a), []byte(v), 0600) }
	productGetSecret = func(s, a string) (string, error) { b, err := os.ReadFile(fromNative(s, a)); return string(b), err }
	if _, err := store.migrate("file", false); err != nil {
		t.Fatal(err)
	}
	cfg, err := productNewConfig("demo", "https://example.invalid")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Users[0]["auth-token"] = strings.Repeat(rand.Text(), 24)
	if err := store.add("demo", cfg); err != nil {
		t.Fatal(err)
	}
	file, expected, err := store.read("demo")
	if err != nil {
		t.Fatal(err)
	}
	if n, err := store.migrate("security", false); err != nil || n != 0 {
		t.Fatal(n, err)
	}
	if r, _, err := store.read("demo"); err != nil || r != file {
		t.Fatal("default changed an existing profile")
	}
	if n, err := store.migrate("security", true); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	ref, got, err := store.read("demo")
	if err != nil || ref.Backend != "security" || !bytes.Equal(got, expected) {
		t.Fatal("incorrect security read-back", err)
	}
	if _, err := (productStore{Path: filepath.Join(dir, "other")}).load(ref); !errors.Is(err, keyring.ErrNotFound) {
		t.Fatal("missing profile was not isolated", err)
	}
	for _, kind := range []string{"keychain", "security", "security"} {
		if n, err := store.migrate(kind, true); err != nil || n != 0 {
			t.Fatal(n, err)
		}
		next, got, err := store.read("demo")
		if err != nil || next.ID != ref.ID || next.Backend != kind || !bytes.Equal(got, expected) {
			t.Fatal("switch replaced or deleted a shared item", err)
		}
	}
	tool := securityTool
	securityTool = filepath.Join(dir, "missing")
	if _, err := store.load(ref); err == nil {
		t.Fatal("tool failure ignored")
	}
	t.Setenv("ARGOCD_CLI_KEYCHAIN_NO_UI", "1")
	if got, err := store.load(ref); err != nil || !bytes.Equal(got, expected) {
		t.Fatal("no-UI mode must stay in process", err)
	}
	t.Setenv("ARGOCD_CLI_KEYCHAIN_NO_UI", "")
	securityTool = tool
	long := append(bytes.Repeat([]byte(rand.Text()), 2500), '\n')
	large, err := store.stage("large", "security", long)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.erase(large); err != nil {
		t.Fatal(err)
	}
	if n, err := store.migrate("file", true); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	if _, err := store.load(ref); !errors.Is(err, keyring.ErrNotFound) {
		t.Fatal("retired item still present")
	}
	if err := store.erase(ref); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tool, []byte("#!/bin/sh\ncat >&2\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := writeSecurityProfile("fixture", expected); err == nil || strings.Contains(err.Error(), hex.EncodeToString(expected)) {
		t.Fatal("unredacted tool failure")
	}
}
