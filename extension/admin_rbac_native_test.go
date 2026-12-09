package commands

import (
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

func TestProductNativeRBAC(t *testing.T) {
	dir := t.TempDir()
	const policy = "p, role:team, applications, sync, qa/*, allow\np, role:team, applications, sync, qa/protected, deny\ng, dev, role:team"
	csv := filepath.Join(dir, "policy.csv")
	require.NoError(t, os.WriteFile(csv, []byte(policy), 0600))
	cm := map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]string{"name": "argocd-rbac-cm", "namespace": "qa"}, "data": map[string]string{"policy.csv": policy, "policy.default": "role:readonly", "policy.extra.csv": "p, dev, clusters, get, */*, allow"}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/api/v1/namespaces/qa/configmaps/argocd-rbac-cm", r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(cm)
	}))
	defer server.Close()
	cfg := kcfg.NewConfig()
	cfg.Clusters["c"] = &kcfg.Cluster{Server: server.URL}
	cfg.Contexts["qa"] = &kcfg.Context{Cluster: "c", Namespace: "qa"}
	cfg.CurrentContext = "qa"
	b, err := clientcmd.Write(*cfg)
	require.NoError(t, err)
	kube := filepath.Join(dir, "config")
	require.NoError(t, os.WriteFile(kube, b, 0600))
	bad := filepath.Join(dir, "invalid.csv")
	require.NoError(t, os.WriteFile(bad, []byte("p, too,few"), 0600))
	for _, bin := range []string{os.Getenv("PRODUCT_TEST_BINARY"), os.Getenv("PRODUCT_NATIVE_BINARY")} {
		run := func(status int, args ...string) string {
			t.Helper()
			cmd := exec.CommandContext(t.Context(), bin, append([]string{"admin", "settings", "rbac"}, args...)...)
			out, err := cmd.CombinedOutput()
			if status == 0 {
				require.NoError(t, err, "%s", out)
			} else {
				var e *exec.ExitError
				require.ErrorAs(t, err, &e)
				require.Equal(t, status, e.ExitCode(), "%s", out)
			}
			return string(out)
		}
		require.Equal(t, "Policy is valid.\n", run(0, "validate", "--policy-file", csv, "--kubeconfig", filepath.Join(dir, "absent")))
		require.Contains(t, run(1, "validate", "--policy-file", bad), "invalid RBAC")
		require.Equal(t, "Yes\n", run(0, "can", "dev", "sync", "app", "qa/member", "--policy-file", csv))
		require.Equal(t, "No\n", run(1, "can", "dev", "sync", "app", "qa/protected", "--policy-file", csv))
		require.Empty(t, run(1, "can", "other", "sync", "app", "qa/member", "--policy-file", csv, "-q"))
		require.Equal(t, "Yes\n", run(0, "can", "other", "get", "app", "qa/member", "-n", "qa", "--kubeconfig", kube))
		require.Equal(t, "Policy is valid.\n", run(0, "validate", "--namespace", "qa", "--kubeconfig", kube))
		require.Equal(t, "Yes\n", run(0, "can", "dev", "get", "cluster", "-n", "qa", "--use-builtin-policy=false", "--kubeconfig", kube))
	}
}
