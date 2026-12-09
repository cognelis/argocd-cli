package commands

import (
	"context"
	"crypto/rand"
	"encoding/pem"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	api "github.com/argoproj/argo-cd/v3/pkg/apiclient/session"
	versionapi "github.com/argoproj/argo-cd/v3/pkg/apiclient/version"
	"github.com/argoproj/argo-cd/v3/server/rbacpolicy"
	sessionserver "github.com/argoproj/argo-cd/v3/server/session"
	versionserver "github.com/argoproj/argo-cd/v3/server/version"
	"github.com/argoproj/argo-cd/v3/util/password"
	sessionmgr "github.com/argoproj/argo-cd/v3/util/session"
	"github.com/argoproj/argo-cd/v3/util/settings"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

// Run the official session service with disposable settings and an in-memory Kubernetes client.
func TestProductBinaryLogin(t *testing.T) {
	bin := os.Getenv("PRODUCT_TEST_BINARY")
	if bin == "" {
		t.Skip("run after building the CLI")
	}
	pass := rand.Text()
	hash, err := password.HashPassword(pass)
	require.NoError(t, err)
	m := meta.ObjectMeta{Namespace: "argocd", Name: "argocd-cm", Labels: map[string]string{"app.kubernetes.io/part-of": "argocd"}}
	cm := &core.ConfigMap{ObjectMeta: m}
	m.Name = "argocd-secret"
	sec := &core.Secret{ObjectMeta: m, Data: map[string][]byte{"admin.password": []byte(hash), "server.secretkey": []byte(rand.Text())}}
	settingsMgr := settings.NewSettingsManager(t.Context(), fake.NewClientset(cm, sec), "argocd")
	mgr := sessionmgr.NewSessionManager(settingsMgr, nil, "", nil, sessionmgr.NewUserStateStorage(nil))
	rpc := grpc.NewServer(grpc.UnaryInterceptor(func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
		for _, v := range metadata.ValueFromIncomingContext(ctx, "token") {
			if v != "" {
				claims, _, err := mgr.Parse(v)
				if err == nil {
					ctx = context.WithValue(ctx, "claims", claims)
				}
			}
		}
		return next(ctx, req)
	}))
	api.RegisterSessionServiceServer(rpc, sessionserver.NewServer(mgr, settingsMgr, nil, rbacpolicy.NewRBACPolicyEnforcer(nil, nil), nil))
	versionapi.RegisterVersionServiceServer(rpc, versionserver.NewServer(nil, func() (bool, error) { return false, nil }))
	serv := httptest.NewUnstartedServer(rpc)
	serv.EnableHTTP2 = true
	serv.StartTLS()
	defer serv.Close()
	defer rpc.Stop()
	home := t.TempDir()
	ca := filepath.Join(home, "ca.pem")
	require.NoError(t, os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: serv.Certificate().Raw}), 0600))
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	t.Setenv("ARGOCD_CLI_CONFIG", filepath.Join(home, "registry"))
	t.Setenv("CODEX_HOME", filepath.Join(home, "codex"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, "claude"))
	t.Setenv("ARGOCD_SERVER", "127.0.0.1:1")
	t.Setenv("ARGOCD_AUTH_TOKEN", rand.Text())
	run := func(ok bool, input string, args ...string) string {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		defer cancel()
		c := exec.CommandContext(ctx, bin, args...)
		c.Stdin = strings.NewReader(input + "\n")
		out, err := c.CombinedOutput()
		if input != "" && strings.Contains(string(out), input) {
			t.Fatal("credential appeared in CLI output")
		}
		if ok && err != nil {
			t.Fatalf("%s failed: %v: %s", args[0], err, out)
		}
		if !ok && err == nil {
			t.Fatalf("%s accepted invalid credentials", args[0])
		}
		return string(out)
	}
	run(true, "", "config", "set", "credential-store", "file", "--allow-plaintext")
	run(true, "", "profile", "add", "a", "--url", serv.URL)
	run(false, rand.Text(), "--profile", "a", "login", serv.Listener.Addr().String(), "--insecure", "--skip-test-tls", "--username", "admin")
	run(true, pass, "--profile", "a", "login", serv.Listener.Addr().String(), "--insecure", "--skip-test-tls", "--username", "admin")
	require.Contains(t, run(true, "", "--profile", "a", "auth", "check"), "admin")
	run(true, pass, "--profile", "a", "auth", "login")
	token, err := mgr.Create("admin:login", 300, rand.Text())
	require.NoError(t, err)
	initArgs := []string{"--profile", "b", "init", "--url", serv.URL, "--server-crt", ca, "--token-stdin", "--language", "zh", "--skill-target", "both"}
	run(false, rand.Text(), initArgs...)
	run(true, token, initArgs...)
	run(false, rand.Text(), append(initArgs, "--replace")...)
	run(false, rand.Text(), "--profile", "b", "auth", "set-token", "--token-stdin")
	run(true, token, "--profile", "b", "auth", "set-token", "--token-stdin")
	require.Contains(t, run(true, "", "auth", "check"), "admin")
	require.Contains(t, run(true, "", "--profile", "a", "auth", "check"), "admin")
	require.Contains(t, run(true, "", "skills", "status"), "current")
	run(true, "", "--profile", "b", "auth", "logout")
	run(false, "", "--profile", "b", "auth", "check")
	require.Contains(t, run(true, "", "--profile", "a", "auth", "check"), "admin")

	run(false, "", "--profile", "unknown", "auth", "check")
}
