package commands

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	clusterapi "github.com/argoproj/argo-cd/v3/pkg/apiclient/cluster"
	appv1 "github.com/argoproj/argo-cd/v3/pkg/apis/application/v1alpha1"
	"github.com/stretchr/testify/require"
	"k8s.io/client-go/tools/clientcmd"
	kcfg "k8s.io/client-go/tools/clientcmd/api"
)

func (s *productClusters) Create(_ context.Context, q *clusterapi.ClusterCreateRequest) (*appv1.Cluster, error) {
	cl := q.Cluster
	require.Equal(s.t, "target", cl.Name)
	require.True(s.t, q.Upsert)
	require.Equal(s.t, s.server, cl.Server)
	require.Equal(s.t, "qa", cl.Labels["tier"])
	require.Equal(s.t, "example", cl.Project)
	require.Equal(s.t, []string{"team"}, cl.Namespaces)
	require.True(s.t, cl.Config.DisableCompression)
	require.True(s.t, cl.Config.BearerToken == s.token)
	s.registered.Add(1)
	return cl, nil
}
func (s *productClusters) Delete(_ context.Context, q *clusterapi.ClusterQuery) (*clusterapi.ClusterResponse, error) {
	require.Equal(s.t, "target", q.Id.Value)
	s.removed.Add(1)
	return &clusterapi.ClusterResponse{}, nil
}

func productClusterRegistration(t *testing.T, s *productClusters) func(func(...string) string, func(...string) string) {
	t.Helper()
	var installs, cleanups atomic.Int32
	s.token = rand.Text()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		path := r.URL.Path
		switch {
		case r.Method == "DELETE":
			require.Contains(t, []string{"/apis/rbac.authorization.k8s.io/v1/clusterrolebindings/argocd-manager-role-binding", "/apis/rbac.authorization.k8s.io/v1/clusterroles/argocd-manager-role", "/api/v1/namespaces/kube-system/serviceaccounts/argocd-manager"}, path)
			cleanups.Add(1)
			w.WriteHeader(200)
			_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"Status","status":"Success"}`))
		case r.Method == "GET" && strings.HasSuffix(path, "-long-lived-token"):
			_ = json.NewEncoder(w).Encode(map[string]any{"apiVersion": "v1", "kind": "Secret", "metadata": map[string]any{"annotations": map[string]string{"kubernetes.io/service-account.name": "argocd-manager"}}, "type": "kubernetes.io/service-account-token", "data": map[string]string{"token": base64.StdEncoding.EncodeToString([]byte(s.token))}})
		case r.Method == "GET":
			require.Contains(t, path, "/namespaces/team/")
			w.WriteHeader(404)
			_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"Status","reason":"NotFound","code":404}`))
		case r.Method == "POST":
			var obj map[string]any
			require.NoError(t, json.NewDecoder(r.Body).Decode(&obj))
			switch obj["kind"] {
			case "Secret":
				require.Equal(t, "/api/v1/namespaces/kube-system/secrets", path)
			case "ServiceAccount":
				require.Equal(t, "/api/v1/namespaces/kube-system/serviceaccounts", path)
			case "Role", "RoleBinding":
				require.Contains(t, path, "/namespaces/team/")
			default:
				t.Errorf("unexpected Kubernetes object: %v", obj["kind"])
			}
			installs.Add(1)
			w.WriteHeader(201)
			_ = json.NewEncoder(w).Encode(obj)
		default:
			t.Errorf("unexpected Kubernetes operation %s %s", r.Method, path)
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(server.Close)
	s.server = server.URL
	cfg := kcfg.NewConfig()
	cfg.Clusters["offline"] = &kcfg.Cluster{Server: "https://unused.invalid"}
	cfg.Clusters["target"] = &kcfg.Cluster{Server: server.URL}
	cfg.Contexts["offline"] = &kcfg.Context{Cluster: "offline"}
	cfg.Contexts["target"] = &kcfg.Context{Cluster: "target"}
	cfg.CurrentContext = "offline"
	b, err := clientcmd.Write(*cfg)
	require.NoError(t, err)
	config := filepath.Join(t.TempDir(), "kubeconfig")
	require.NoError(t, os.WriteFile(config, b, 0600))
	t.Setenv("KUBECONFIG", config)
	return func(check, fail func(...string) string) {
		t.Helper()
		before, removed := installs.Load(), cleanups.Load()
		var secret struct {
			Metadata   struct{ Name string }
			StringData map[string]string
		}
		require.NoError(t, json.Unmarshal([]byte(check("admin", "cluster", "generate-spec", "target", "--kubeconfig", config, "--exec-command", "example-provider", "--exec-command-env", "REGION=west", "--in-cluster", "--shard", "7", "--project", "example", "-o", "json")), &secret))
		require.Contains(t, secret.Metadata.Name, "cluster-kubernetes.default.svc-")
		require.Equal(t, "7", secret.StringData["shard"])
		require.Equal(t, "example", secret.StringData["project"])
		require.Contains(t, secret.StringData["config"], "example-provider")
		require.Equal(t, before, installs.Load())
		require.Contains(t, fail("cluster", "add", "missing", "--kubeconfig", config), "does not exist")
		require.Contains(t, check("cluster", "add", "target", "--kubeconfig", config, "--upsert", "-y", "--disable-compression", "--project", "example", "--namespace", "team", "--label", "tier=qa"), "added")
		require.Equal(t, before+4, installs.Load())
		require.Contains(t, check("cluster", "rm", "target", "-y"), "removed")
		require.Equal(t, removed+3, cleanups.Load())
	}
}
