package commands

import (
	"bytes"
	"compress/gzip"
	"crypto/rand"
	"encoding/json"
	"github.com/alicebob/miniredis/v2"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	"k8s.io/client-go/tools/clientcmd"
)

func productTestAdminClusters(t *testing.T, mux *http.ServeMux) func(func(...string) string) {
	t.Helper()
	const server = "https://registered.invalid:7443/path"
	token := rand.Text()
	cache := miniredis.RunT(t)
	cache.RequireAuth(token)
	t.Setenv("REDIS_CREDS_DIR_PATH", "")
	t.Setenv("REDIS_USERNAME", "")
	t.Setenv("REDIS_PASSWORD", token)
	key := "cluster|info|" + server + "|1.8.3"
	var compressed bytes.Buffer
	writer := gzip.NewWriter(&compressed)
	record := `{"connectionState":{"status":"Successful"},"applicationsCount":3,"cacheInfo":{"resourcesCount":17}}`
	_, err := writer.Write([]byte(record))
	require.NoError(t, err)
	require.NoError(t, writer.Close())
	require.NoError(t, cache.Set(key, record))
	require.NoError(t, cache.Set(key+".gz", compressed.String()))
	config, err := json.Marshal(map[string]string{"bearerToken": token})
	require.NoError(t, err)
	type clusterSecret struct {
		APIVersion string            `json:"apiVersion"`
		Kind       string            `json:"kind"`
		Metadata   map[string]string `json:"metadata"`
		Data       map[string][]byte `json:"data"`
	}
	secret := clusterSecret{"v1", "Secret", map[string]string{"name": "remote", "resourceVersion": "250"}, map[string][]byte{"name": []byte("remote"), "server": []byte(server), "config": config, "custom": []byte("retain")}}
	var mu sync.Mutex
	updates := 0
	write := func(w http.ResponseWriter, obj any) {
		w.Header().Set("Content-Type", "application/json")
		require.NoError(t, json.NewEncoder(w).Encode(obj))
	}
	mux.HandleFunc("GET /api/v1/namespaces/delivery/configmaps/argocd-cm", func(w http.ResponseWriter, r *http.Request) {
		write(w, map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "data": map[string]string{"cluster.inClusterEnabled": "false"}})
	})
	mux.HandleFunc("GET /api/v1/namespaces/delivery/secrets", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		require.Equal(t, "argocd.argoproj.io/secret-type=cluster", r.URL.Query().Get("labelSelector"))
		items := []clusterSecret{}
		metadata := map[string]string{}
		if r.URL.Query().Get("continue") == "" {
			metadata["continue"] = "page2"
		} else {
			require.Equal(t, "page2", r.URL.Query().Get("continue"))
			items = append(items, secret)
		}
		write(w, map[string]any{"apiVersion": "v1", "kind": "SecretList", "metadata": metadata, "items": items})
	})
	mux.HandleFunc("PUT /api/v1/namespaces/delivery/secrets/remote", func(w http.ResponseWriter, r *http.Request) {
		var next clusterSecret
		require.NoError(t, json.NewDecoder(r.Body).Decode(&next))
		require.Equal(t, "250", next.Metadata["resourceVersion"])
		require.Equal(t, "retain", string(next.Data["custom"]))
		require.True(t, string(next.Data["config"]) == string(config), "changed cluster authentication")
		mu.Lock()
		defer mu.Unlock()
		secret = next
		updates++
		write(w, secret)
	})
	mux.HandleFunc("GET /apis/argoproj.io/v1alpha1/namespaces/delivery/applications", func(w http.ResponseWriter, r *http.Request) {
		write(w, map[string]any{"apiVersion": "argoproj.io/v1alpha1", "kind": "ApplicationList", "items": []any{
			map[string]any{"metadata": map[string]string{"name": "named"}, "spec": map[string]any{"destination": map[string]string{"name": "remote", "namespace": "ignored"}}, "status": map[string]any{"resources": []any{map[string]string{"namespace": "web"}, map[string]string{"kind": "Namespace"}}}},
			map[string]any{"metadata": map[string]string{"name": "url"}, "spec": map[string]any{"destination": map[string]string{"server": server, "namespace": "api"}}},
		}})
	})
	state := func() (int, string, string) {
		mu.Lock()
		defer mu.Unlock()
		return updates, string(secret.Data["namespaces"]), string(secret.Data["clusterResources"])
	}
	return func(run func(...string) string) {
		t.Helper()
		for _, codec := range []string{"gzip", "none"} {
			args := []string{"cluster", "stats", "remote", "--replicas=2", "--redis", cache.Addr(), "--port-forward-redis=false", "--redis-compress", codec}
			require.Equal(t, []string{server, "0", "Successful", "2", "3", "17"}, strings.Fields(strings.Split(strings.TrimSpace(run(args...)), "\n")[1]))
		}
		summary := run("cluster", "shards", "--replicas=2", "--redis", cache.Addr(), "--port-forward-redis=false")
		require.Contains(t, summary, "17 (100%)")
		before, _, _ := state()
		out := run("cluster", "namespaces")
		require.Contains(t, out, server)
		require.Contains(t, out, "api,web")
		require.NotContains(t, out, "ignored")
		enable := []string{"cluster", "namespaces", "enable-namespaced-mode", "https://*", "--cluster-resources"}
		run(append(enable, "--max-namespace-count=1", "--dry-run=false")...)
		require.Contains(t, run(append(enable, "--max-namespace-count=2")...), "dry run")
		count, _, _ := state()
		require.Equal(t, before, count)
		run(append(enable, "--max-namespace-count=2", "--dry-run=false")...)
		count, names, allow := state()
		require.Equal(t, before+1, count)
		require.Equal(t, "api,web", names)
		require.Equal(t, "true", allow)
		run("cluster", "namespaces", "disable-namespaced-mode", server, "--dry-run=false")
		count, names, _ = state()
		require.Equal(t, before+2, count)
		require.Empty(t, names)
		file := filepath.Join(t.TempDir(), "kubeconfig")
		out = run("cluster", "kubeconfig", server, file)
		require.False(t, strings.Contains(out, token))
		stat, err := os.Stat(file)
		require.NoError(t, err)
		require.Equal(t, os.FileMode(0600), stat.Mode().Perm())
		cfg, err := clientcmd.LoadFromFile(file)
		require.NoError(t, err)
		require.Equal(t, server, cfg.Clusters[cfg.CurrentContext].Server)
		require.Equal(t, "delivery", cfg.Contexts[cfg.CurrentContext].Namespace)
		require.True(t, cfg.AuthInfos[cfg.CurrentContext].Token == token, "incorrect cluster identity")
	}
}
