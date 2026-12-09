package commands

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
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

func TestProductNativeAdmin(t *testing.T) {
	bin, slim := os.Getenv("PRODUCT_TEST_BINARY"), os.Getenv("PRODUCT_NATIVE_BINARY")
	if bin == "" || slim == "" {
		t.Skip("run with both built binaries")
	}
	temp := t.TempDir()
	t.Setenv("HOME", temp)
	t.Setenv("ARGOCD_CLI_CONFIG", filepath.Join(temp, "registry"))
	t.Setenv("XDG_CONFIG_HOME", temp)
	t.Setenv("KUBECTL_EXTERNAL_DIFF", "")
	key, initial := rand.Text(), rand.Text()
	var redis atomic.Bool
	var updates, creates atomic.Int32
	appProject := map[string]any{"apiVersion": "argoproj.io/v1alpha1", "kind": "AppProject", "metadata": map[string]string{"name": "demo", "namespace": "delivery", "resourceVersion": "899"}, "spec": map[string]any{"unknown": "keep", "roles": []map[string]any{{"name": "deploy", "policies": []string{"p, proj:demo:deploy, applications, get, demo/*, allow"}}}}}
	mux := http.NewServeMux()
	checkClusters := productTestAdminClusters(t, mux)
	write := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(v)
	}
	secret := func(name, k, v string) map[string]any {
		return map[string]any{"apiVersion": "v1", "kind": "Secret", "metadata": map[string]string{"name": name, "namespace": "delivery"}, "data": map[string]string{k: base64.StdEncoding.EncodeToString([]byte(v))}}
	}
	mux.HandleFunc("GET /api/v1/namespaces/delivery/secrets/argocd-initial-admin-secret", func(w http.ResponseWriter, r *http.Request) {
		write(w, secret("argocd-initial-admin-secret", "password", initial))
	})
	mux.HandleFunc("POST /api/v1/namespaces/delivery/secrets", func(w http.ResponseWriter, r *http.Request) {
		if redis.Swap(true) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(409)
			write(w, map[string]any{"kind": "Status", "apiVersion": "v1", "reason": "AlreadyExists", "code": 409, "status": "Failure"})
			return
		}
		var s struct{ Data map[string][]byte }
		require.NoError(t, json.NewDecoder(r.Body).Decode(&s))
		require.True(t, len(s.Data["auth"]) >= 16)
		creates.Add(1)
		write(w, secret("argocd-redis", "auth", rand.Text()))
	})
	mux.HandleFunc("GET /api/v1/namespaces/delivery/secrets/argocd-redis", func(w http.ResponseWriter, r *http.Request) { write(w, secret("argocd-redis", "auth", rand.Text())) })
	mux.HandleFunc("GET /apis/argoproj.io/v1alpha1/namespaces/delivery/appprojects", func(w http.ResponseWriter, r *http.Request) {
		write(w, map[string]any{"apiVersion": "argoproj.io/v1alpha1", "kind": "AppProjectList", "items": []any{appProject}})
	})
	mux.HandleFunc("PUT /apis/argoproj.io/v1alpha1/namespaces/delivery/appprojects/demo", func(w http.ResponseWriter, r *http.Request) {
		var obj struct {
			Metadata struct{ ResourceVersion string }
			Spec     struct {
				Unknown string
				Roles   []struct{ Policies []string }
			}
		}
		require.NoError(t, json.NewDecoder(r.Body).Decode(&obj))
		require.Equal(t, "899", obj.Metadata.ResourceVersion)
		require.Equal(t, "keep", obj.Spec.Unknown)
		require.Contains(t, obj.Spec.Roles[0].Policies, "p, proj:demo:deploy, applications, sync, demo/*, allow")
		updates.Add(1)
		write(w, appProject)
	})
	mux.HandleFunc("GET /api", func(w http.ResponseWriter, r *http.Request) { write(w, map[string]any{"versions": []string{"v1"}}) })
	mux.HandleFunc("GET /apis", func(w http.ResponseWriter, r *http.Request) {
		write(w, map[string]any{"groups": []any{map[string]any{"name": "apps", "preferredVersion": map[string]string{"groupVersion": "apps/v1", "version": "v1"}}}})
	})
	mux.HandleFunc("GET /api/v1", func(w http.ResponseWriter, r *http.Request) {
		write(w, map[string]any{"groupVersion": "v1", "resources": []any{}})
	})
	mux.HandleFunc("GET /apis/apps/v1", func(w http.ResponseWriter, r *http.Request) {
		write(w, map[string]any{"groupVersion": "apps/v1", "resources": []any{map[string]any{"name": "deployments", "kind": "Deployment", "namespaced": true}}})
	})
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+key {
			w.WriteHeader(403)
			return
		}
		mux.ServeHTTP(w, r)
	}))
	defer srv.Close()
	cfg := map[string]any{"kind": "Config", "apiVersion": "v1", "current-context": "local", "clusters": []any{map[string]any{"name": "local", "cluster": map[string]any{"server": srv.URL, "insecure-skip-tls-verify": true}}}, "users": []any{map[string]any{"name": "operator", "user": map[string]any{"token": key}}}, "contexts": []any{map[string]any{"name": "local", "context": map[string]string{"cluster": "local", "user": "operator", "namespace": "delivery"}}}}
	kubeconfig := filepath.Join(temp, "kubeconfig")
	b, err := json.Marshal(cfg)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(kubeconfig, b, 0600))
	t.Setenv("KUBECONFIG", kubeconfig)
	role := filepath.Join(temp, "role.yaml")
	require.NoError(t, os.WriteFile(role, []byte("apiVersion: rbac.authorization.k8s.io/v1\nkind: ClusterRole\nrules:\n- apiGroups: [apps]\n  resources: [deployments]\n  verbs: [create]\n"), 0600))
	for _, binary := range []string{bin, slim} {
		run := func(args ...string) string {
			t.Helper()
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			b, err := exec.CommandContext(ctx, binary, append([]string{"admin"}, args...)...).CombinedOutput()
			if strings.Contains(string(b), key) {
				t.Fatal("Kubernetes credential in CLI output")
			}
			if err != nil {
				var exit *exec.ExitError
				if errors.As(err, &exit) {
					t.Fatalf("admin %s failed: %s", args[0], b)
				}
				t.Fatal(err)
			}
			return string(b)
		}
		require.True(t, strings.HasPrefix(run("initial-password"), initial+"\n"))
		checkClusters(run)
		require.Contains(t, run("redis-initial-password"), "configured properly")
		require.Contains(t, run("proj", "generate-allow-list", role, "demo"), "kind: Deployment")
		args := []string{"proj", "update-role-policy", "d*", "set", "sync", "--role", "dep*", "--permission", "allow", "--resource", "applications", "--scope", "*"}
		before := updates.Load()
		require.Contains(t, run(args...), "demo/*")
		require.Equal(t, before, updates.Load())
		require.Contains(t, run(append(args, "--dry-run=false")...), "demo/*")
		require.Equal(t, before+1, updates.Load())
		repo := run("repo", "generate-spec", "https://repo.invalid/team/sample.git", "--project", "demo", "-o", "json")
		require.Contains(t, repo, "repo-1857253421")
		require.Contains(t, repo, "repository")
		proj := filepath.Join(t.TempDir(), "project.yaml")
		original := []byte("metadata: {name: demo, namespace: delivery}\nspec: {description: old}\nstatus: {}\n")
		require.NoError(t, os.WriteFile(proj, original, 0600))
		run("proj", "generate-spec", "demo", "-f", proj, "--description", "new", "--inline")
		updated, err := os.ReadFile(proj)
		require.NoError(t, err)
		require.Contains(t, string(updated), "description: new")
		require.Contains(t, string(updated), "kind: AppProject")
		require.Contains(t, string(updated), "apiVersion: argoproj.io/v1alpha1")
		require.NotContains(t, string(updated), "status:")
		backup, err := os.ReadFile(proj + ".back")
		require.NoError(t, err)
		require.Equal(t, original, backup)
		a, b := filepath.Join(temp, "a.json"), filepath.Join(temp, "b.json")
		require.NoError(t, os.WriteFile(a, []byte(`{"applications":[{"name":"demo","health":"Healthy"}]}`), 0600))
		require.NoError(t, os.WriteFile(b, []byte(`{"applications":[]}`), 0600))
		require.Contains(t, run("app", "diff-reconcile-results", a, b), "Healthy")
	}
	require.EqualValues(t, 1, creates.Load())
}
