package commands

import (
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

	"github.com/stretchr/testify/require"
	"k8s.io/client-go/tools/clientcmd"
	kcfg "k8s.io/client-go/tools/clientcmd/api"
)

func TestProductNativeBackup(t *testing.T) {
	for _, bin := range []string{os.Getenv("PRODUCT_TEST_BINARY"), os.Getenv("PRODUCT_NATIVE_BINARY")} {
		require.NotEmpty(t, bin)
		t.Run(filepath.Base(bin), func(t *testing.T) {
			const control = "control"
			var writes, updates, prunes atomic.Int32
			newObj := func(kind, ns, name string) map[string]any {
				version := "argoproj.io/v1alpha1"
				if kind == "ConfigMap" || kind == "Secret" {
					version = "v1"
				}
				return map[string]any{"apiVersion": version, "kind": kind, "metadata": map[string]any{"name": name, "namespace": ns, "resourceVersion": "15", "uid": "fixture-" + name}}
			}
			app := newObj("Application", "team-a", "app")
			app["spec"] = map[string]string{"project": "current"}
			app["operation"] = map[string]any{"sync": map[string]any{}}
			app["metadata"].(map[string]any)["labels"] = map[string]string{"app.kubernetes.io/instance": "existing"}
			stale := newObj("Application", "team-a", "stale")
			stale["metadata"].(map[string]any)["finalizers"] = []string{"resources-finalizer.argocd.argoproj.io"}
			hold := newObj("Application", "team-a", "hold")
			hold["metadata"].(map[string]any)["labels"] = map[string]string{"keep": "yes"}
			projects := newObj("AppProject", control, "default")
			cm := newObj("ConfigMap", control, "argocd-cm")
			builtin := newObj("Secret", control, "argocd-secret")
			sentinel := rand.Text()
			builtin["data"] = map[string][]byte{"key": []byte(sentinel)}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				p := r.URL.Path
				write := func(v any) { require.NoError(t, json.NewEncoder(w).Encode(v)) }
				if r.Method != "GET" {
					writes.Add(1)
				}
				switch r.Method {
				case "GET":
					if strings.HasSuffix(p, "/applications/app") {
						write(app)
						return
					}
					var items []any
					var kind, version string
					switch p {
					case "/api/v1/namespaces/control/configmaps":
						kind, version, items = "ConfigMap", "v1", []any{cm, newObj("ConfigMap", control, "unrelated")}
					case "/api/v1/namespaces/control/secrets":
						kind, version, items = "Secret", "v1", []any{builtin, newObj("Secret", control, "unrelated")}
					case "/apis/argoproj.io/v1alpha1/namespaces/control/appprojects":
						kind, version, items = "AppProject", "argoproj.io/v1alpha1", []any{projects}
					case "/apis/argoproj.io/v1alpha1/applications":
						kind, version, items = "Application", "argoproj.io/v1alpha1", []any{app, stale, hold, newObj("Application", "outside", "outside")}
					case "/apis/argoproj.io/v1alpha1/applicationsets":
						kind, version, items = "ApplicationSet", "argoproj.io/v1alpha1", []any{}
					default:
						t.Errorf("unexpected read %s", p)
						w.WriteHeader(404)
						return
					}
					write(map[string]any{"apiVersion": version, "kind": kind + "List", "items": items})
				case "PUT":
					require.Contains(t, p, "/namespaces/team-a/applications/")
					var obj map[string]any
					require.NoError(t, json.NewDecoder(r.Body).Decode(&obj))
					if strings.HasSuffix(p, "/app") {
						if updates.Add(1) == 1 {
							w.WriteHeader(409)
							write(map[string]any{"apiVersion": "v1", "kind": "Status", "reason": "Conflict", "code": 409})
							return
						}
						require.Empty(t, obj["operation"])
						require.Equal(t, "restored", obj["spec"].(map[string]any)["project"])
						require.Equal(t, "existing", obj["metadata"].(map[string]any)["labels"].(map[string]any)["app.kubernetes.io/instance"])
					} else {
						require.True(t, strings.HasSuffix(p, "/stale"))
						require.Empty(t, obj["metadata"].(map[string]any)["finalizers"])
					}
					write(obj)
				case "DELETE":
					require.True(t, strings.HasSuffix(p, "/stale"))
					var opts struct {
						Preconditions struct{ UID, ResourceVersion string }
					}
					require.NoError(t, json.NewDecoder(r.Body).Decode(&opts))
					require.Equal(t, "fixture-stale", opts.Preconditions.UID)
					require.Equal(t, "15", opts.Preconditions.ResourceVersion)
					prunes.Add(1)
					write(map[string]any{"apiVersion": "v1", "kind": "Status", "status": "Success"})
				default:
					t.Errorf("unexpected write %s %s", r.Method, p)
					w.WriteHeader(404)
				}
			}))
			defer srv.Close()
			cfg := kcfg.NewConfig()
			cfg.Clusters["k"] = &kcfg.Cluster{Server: srv.URL}
			cfg.Contexts["c"] = &kcfg.Context{Cluster: "k", Namespace: control}
			cfg.CurrentContext = "c"
			raw, err := clientcmd.Write(*cfg)
			require.NoError(t, err)
			dir := t.TempDir()
			file := filepath.Join(dir, "k")
			require.NoError(t, os.WriteFile(file, raw, 0600))
			run := func(input string, ok bool, name string, args ...string) string {
				t.Helper()
				argv := append([]string{"admin", name, "--kubeconfig", file, "--application-namespaces", "team-*", "--applicationset-namespaces", "team-*"}, args...)
				cmd := exec.CommandContext(t.Context(), bin, argv...)
				cmd.Stdin = strings.NewReader(input)
				out, err := cmd.CombinedOutput()
				require.False(t, strings.Contains(string(out), sentinel))
				if ok {
					require.NoError(t, err, "%s", out)
				} else {
					require.Error(t, err)
				}
				return string(out)
			}
			archive := filepath.Join(dir, "backup")
			run("", true, "export", "-o", archive)
			dump, err := os.ReadFile(archive)
			require.NoError(t, err)
			require.Contains(t, string(dump), "name: argocd-secret")
			require.NotContains(t, string(dump), "unrelated")
			require.NotContains(t, string(dump), "outside")
			require.NotContains(t, string(dump), "resourceVersion:")
			info, err := os.Stat(archive)
			require.NoError(t, err)
			require.Equal(t, os.FileMode(0600), info.Mode().Perm())
			imported := "apiVersion: argoproj.io/v1alpha1\nkind: Application\nmetadata:\n  name: app\n  namespace: team-a\n  labels:\n    app.kubernetes.io/instance: other\nspec:\n  project: restored\n"
			// Keep the other desired objects in the input so only the stale application can be pruned.
			for _, obj := range []map[string]any{projects, cm, builtin} {
				b, err := json.Marshal(obj)
				require.NoError(t, err)
				imported += "---\n" + string(b) + "\n"
			}
			args := []string{"-", "--override-on-conflict", "--stop-operation", "--ignore-tracking", "--prune", "--skip-resources-with-label", "keep=yes"}
			require.Contains(t, run(imported, true, "import", append(append([]string(nil), args...), "--dry-run")...), "dry run")
			run(imported+"---\nkind: Pod\napiVersion: v1\n", false, "import", args...)
			require.Zero(t, writes.Load())
			require.Contains(t, run(imported, true, "import", args...), "pruned")
			require.EqualValues(t, 2, updates.Load())
			require.EqualValues(t, 1, prunes.Load())
		})
	}
}
