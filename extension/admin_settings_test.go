package commands

import (
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"k8s.io/client-go/tools/clientcmd"
	kcfg "k8s.io/client-go/tools/clientcmd/api"
)

func TestProductSettingsOverrides(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, v any) string {
		t.Helper()
		b, err := json.Marshal(v)
		require.NoError(t, err)
		p := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(p, b, 0600))
		return p
	}
	cm := map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]string{"name": "argocd-cm"}, "data": map[string]string{
		"accounts.audit": "login", "resource.compareoptions": "ignoreResourceStatusField: none",
		"resource.customizations.health.demo.io_Widget":                "return {status='Healthy',message=obj.metadata.name}",
		"resource.customizations.ignoreDifferences.demo.io_Widget":     "jqPathExpressions: ['.spec.noise']",
		"resource.customizations.ignoreResourceUpdates.demo.io_Widget": "jsonPointers: [/spec/count]",
		"resource.customizations.actions.demo.io_Widget":               "discovery.lua: |\n  return {change={disabled=false}}\ndefinitions:\n- name: change\n  action.lua: |\n    obj.spec.count = tonumber(actionParams.count)\n    return obj",
	}}
	cmFile := write("settings", cm)
	secret := rand.Text()
	sec := map[string]any{"apiVersion": "v1", "kind": "Secret", "metadata": map[string]string{"name": "argocd-secret"}, "data": map[string][]byte{"server.secretkey": []byte(secret)}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/namespaces/qa/configmaps/argocd-cm":
			require.NoError(t, json.NewEncoder(w).Encode(cm))
		case "/api/v1/namespaces/qa/secrets/argocd-secret":
			require.NoError(t, json.NewEncoder(w).Encode(sec))
		default:
			t.Errorf("unexpected Kubernetes read: %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	cfg := kcfg.NewConfig()
	cfg.Clusters["local"] = &kcfg.Cluster{Server: srv.URL}
	cfg.Contexts["local"] = &kcfg.Context{Cluster: "local", Namespace: "qa"}
	cfg.CurrentContext = "local"
	b, err := clientcmd.Write(*cfg)
	require.NoError(t, err)
	kube := filepath.Join(dir, "kube")
	require.NoError(t, os.WriteFile(kube, b, 0600))
	obj := write("widget", map[string]any{"apiVersion": "demo.io/v1", "kind": "Widget", "metadata": map[string]string{"name": "target"}, "spec": map[string]any{"noise": "changes", "count": 4, "stamp": 9007199254740993}})
	deploy := write("deploy", map[string]any{"apiVersion": "apps/v1", "kind": "Deployment", "metadata": map[string]string{"name": "work"}, "spec": map[string]any{"template": map[string]any{"metadata": map[string]any{}}}})
	missing := filepath.Join(dir, "missing")
	for _, bin := range []string{os.Getenv("PRODUCT_TEST_BINARY"), os.Getenv("PRODUCT_NATIVE_BINARY")} {
		run := func(args ...string) string {
			t.Helper()
			cmd := exec.CommandContext(t.Context(), bin, append([]string{"admin", "settings"}, args...)...)
			out, err := cmd.CombinedOutput()
			require.NoError(t, err, "%s", out)
			require.NotContains(t, string(out), secret)
			return string(out)
		}
		require.Contains(t, run("validate", "--argocd-cm-path", cmFile, "--kubeconfig", missing, "--group", "accounts"), "2 accounts")
		require.Contains(t, run("validate", "--load-cluster-settings", "--kubeconfig", kube, "--group", "general"), "SSO is not configured")
		over := func(args ...string) string {
			return run(append([]string{"--argocd-cm-path", cmFile, "resource-overrides"}, args...)...)
		}
		require.Contains(t, over("health", obj), "MESSAGE: target")
		require.Contains(t, over("health", deploy), "STATUS: Healthy")
		require.Contains(t, over("ignore-differences", obj), "noise")
		require.Contains(t, over("ignore-resource-updates", obj), "count")
		require.Contains(t, over("list-actions", obj), "change")
		require.Contains(t, over("list-actions", deploy), "restart")
		out := over("action", obj, "change", "--param", "count=8")
		require.Contains(t, out, "count: 8")
		require.NotContains(t, out, "9007199254740992")
		require.Contains(t, over("run-action", deploy, "restart"), "restartedAt")
	}
}
