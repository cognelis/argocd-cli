package commands

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestProductNotificationCommands(t *testing.T) {
	secret := rand.Text()
	var posted atomic.Value
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "POST", r.Method)
		require.True(t, r.Header.Get("Authorization") == "Bearer "+secret)
		posted.Store(r.URL.Path)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer receiver.Close()
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("ARGOCD_CLI_CONFIG", filepath.Join(dir, "profile"))
	t.Setenv("KUBECONFIG", filepath.Join(dir, "absent"))
	file := func(name string, obj any) string {
		b, err := json.Marshal(obj)
		require.NoError(t, err)
		path := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(path, b, 0600))
		return path
	}
	cm := file("settings.yaml", map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]string{"name": "argocd-notifications-cm"}, "data": map[string]string{
		"trigger.deployed":     "- when: app.status.sync.status == 'Synced'\n  send: [notice]",
		"template.notice":      "message: '{{.app.metadata.name}} goes to {{.context.stage}}'\nwebhook:\n  test:\n    method: POST\n    path: /{{.app.metadata.name}}",
		"service.webhook.test": "url: " + receiver.URL + "\nheaders:\n- name: Authorization\n  value: Bearer $credential",
		"context":              "stage: test",
	}})
	app := file("application.yaml", map[string]any{"apiVersion": "argoproj.io/v1alpha1", "kind": "Application", "metadata": map[string]string{"name": "demo"}, "status": map[string]any{"sync": map[string]string{"status": "Synced"}}})
	sec := file("secret.yaml", map[string]any{"apiVersion": "v1", "kind": "Secret", "metadata": map[string]string{"name": "argocd-notifications-secret"}, "stringData": map[string]string{"credential": secret}})
	for _, binary := range []string{os.Getenv("PRODUCT_TEST_BINARY"), os.Getenv("PRODUCT_NATIVE_BINARY")} {
		if binary == "" {
			t.Skip("run with the built binaries")
		}
		run := func(args ...string) string {
			t.Helper()
			ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, binary, append([]string{"admin", "notifications", "--config-map", cm, "--secret", sec}, args...)...)
			var out, log bytes.Buffer
			cmd.Stdout = &out
			cmd.Stderr = &log
			err := cmd.Run()
			require.False(t, strings.Contains(log.String()+out.String(), secret), "credential in output")
			require.NoError(t, err, "%s", log.String())
			return out.String()
		}
		require.Equal(t, "notice", strings.TrimSpace(run("template", "get", "-o", "name")))
		require.Contains(t, run("trigger", "get", "deployed", "-o", "yaml"), "Synced")
		require.Contains(t, run("trigger", "run", "deployed", app), "true")
		require.Contains(t, run("template", "notify", "notice", app), "demo goes to test")
		posted.Store("")
		run("template", "notify", "notice", app, "--recipient", "test:destination")
		require.Equal(t, "/demo", posted.Load())
	}
}
