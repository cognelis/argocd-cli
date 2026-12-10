package commands

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	argo "github.com/argoproj/argo-cd/v3/pkg/apis/application/v1alpha1"
	appclient "github.com/argoproj/argo-cd/v3/pkg/client/clientset/versioned"
	repo "github.com/argoproj/argo-cd/v3/reposerver/apiclient"
	"github.com/cognelis/argocd-cli/test/fixture"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	v1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	kcfg "k8s.io/client-go/tools/clientcmd/api"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
)

type productReconcileRepo struct {
	repo.UnimplementedRepoServerServiceServer
	calls atomic.Int32
}

const productTestRevision = "1111111111111111111111111111111111111111"

func (r *productReconcileRepo) GenerateManifest(_ context.Context, _ *repo.ManifestRequest) (*repo.ManifestResponse, error) {
	r.calls.Add(1)
	return &repo.ManifestResponse{Revision: productTestRevision, Manifests: []string{`{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"desired","namespace":"delivery"},"data":{"desired":"yes"}}`}}, nil
}
func (r *productReconcileRepo) ResolveRevision(_ context.Context, _ *repo.ResolveRevisionRequest) (*repo.ResolveRevisionResponse, error) {
	return &repo.ResolveRevisionResponse{Revision: productTestRevision}, nil
}

func TestProductCoreRuntime(t *testing.T) {
	bin := os.Getenv("PRODUCT_TEST_BINARY")
	if bin == "" || os.Getenv("KUBEBUILDER_ASSETS") == "" {
		t.Skip("requires the complete binary and loopback envtest control plane")
	}
	crds := os.Getenv("PRODUCT_CRD_DIR")
	if crds == "" {
		t.Fatal("missing path to the pinned Argo CD CRDs")
	}
	env := envtest.Environment{CRDDirectoryPaths: []string{crds}, ErrorIfCRDPathMissing: true}
	cfg, err := env.Start()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, env.Stop()) })
	ctx := t.Context()
	k, err := kubernetes.NewForConfig(cfg)
	require.NoError(t, err)
	apps, err := appclient.NewForConfig(cfg)
	require.NoError(t, err)
	const ns = "delivery"
	_, err = k.CoreV1().Namespaces().Create(ctx, &v1.Namespace{ObjectMeta: meta.ObjectMeta{Name: ns}}, meta.CreateOptions{})
	require.NoError(t, err)
	for _, name := range []string{"argocd-cm", "argocd-rbac-cm", "argocd-cmd-params-cm"} {
		m := meta.ObjectMeta{Name: name, Namespace: ns, Labels: map[string]string{"app.kubernetes.io/part-of": "argocd"}}
		_, err = k.CoreV1().ConfigMaps(ns).Create(ctx, &v1.ConfigMap{ObjectMeta: m, Data: map[string]string{"admin.enabled": "false"}}, meta.CreateOptions{})
		require.NoError(t, err)
	}
	_, err = k.CoreV1().Secrets(ns).Create(ctx, &v1.Secret{ObjectMeta: meta.ObjectMeta{Name: "argocd-secret", Namespace: ns, Labels: map[string]string{"app.kubernetes.io/part-of": "argocd"}}, Data: map[string][]byte{"server.secretkey": []byte(rand.Text())}}, meta.CreateOptions{})
	require.NoError(t, err)
	sv := apps.ArgoprojV1alpha1()
	_, err = sv.AppProjects(ns).Create(ctx, &argo.AppProject{ObjectMeta: meta.ObjectMeta{Name: "default", Namespace: ns}, Spec: argo.AppProjectSpec{SourceRepos: []string{"*"}, Destinations: []argo.ApplicationDestination{{Namespace: "*", Server: "*"}}}}, meta.CreateOptions{})
	require.NoError(t, err)
	app, err := sv.Applications(ns).Create(ctx, &argo.Application{ObjectMeta: meta.ObjectMeta{Name: "example", Namespace: ns, Labels: map[string]string{"fixture": "local"}}, Spec: argo.ApplicationSpec{Source: &argo.ApplicationSource{RepoURL: "https://repo.invalid/example", Path: "deploy", TargetRevision: productTestRevision}, Destination: argo.ApplicationDestination{Server: "https://kubernetes.default.svc", Namespace: ns}}, Status: argo.ApplicationStatus{Sync: argo.SyncStatus{Status: "Synced"}}}, meta.CreateOptions{})
	require.NoError(t, err)
	dir := t.TempDir()
	_, err = sv.Applications(ns).Create(ctx, &argo.Application{
		ObjectMeta: meta.ObjectMeta{Name: "neighbor", Namespace: ns, Labels: app.Labels},
		Spec:       app.Spec,
	}, meta.CreateOptions{})
	require.NoError(t, err)
	server := grpc.NewServer()
	service := new(productReconcileRepo)
	repo.RegisterRepoServerServiceServer(server, service)
	remote := httptest.NewUnstartedServer(server)
	remote.EnableHTTP2 = true
	remote.StartTLS()
	defer remote.Close()
	defer server.Stop()
	redis := miniredis.RunT(t)
	_, err = k.CoreV1().Secrets(ns).Create(ctx, &v1.Secret{ObjectMeta: meta.ObjectMeta{Name: "argocd-redis", Namespace: ns}}, meta.CreateOptions{})
	require.NoError(t, err)
	for name, label := range map[string]string{"repo-0": "argocd-repo-server", "redis-0": "argocd-redis", "api-0": "argocd-server"} {
		pod, err := k.CoreV1().Pods(ns).Create(ctx, &v1.Pod{ObjectMeta: meta.ObjectMeta{Name: name, Labels: map[string]string{"app.kubernetes.io/name": label}}, Spec: v1.PodSpec{Containers: []v1.Container{{Name: "fixture", Image: "unused.invalid/fixture"}}}}, meta.CreateOptions{})
		require.NoError(t, err)
		pod.Status.Phase = v1.PodRunning
		_, err = k.CoreV1().Pods(ns).UpdateStatus(ctx, pod, meta.UpdateOptions{})
		require.NoError(t, err)
	}
	target, err := url.Parse(cfg.Host)
	require.NoError(t, err)
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.Transport, err = rest.TransportFor(cfg)
	require.NoError(t, err)
	kubeToken := rand.Text()
	mux := http.NewServeMux()
	mux.HandleFunc("/api/v1/namespaces/delivery/pods/repo-0/portforward", func(w http.ResponseWriter, r *http.Request) {
		testkube.Forward(w, r, remote.Listener.Addr().String(), 8081)
	})
	mux.HandleFunc("/api/v1/namespaces/delivery/pods/redis-0/portforward", func(w http.ResponseWriter, r *http.Request) { testkube.Forward(w, r, redis.Addr(), 6379) })
	var serverAddress atomic.Value
	mux.HandleFunc("/api/v1/namespaces/delivery/pods/api-0/portforward", func(w http.ResponseWriter, r *http.Request) {
		testkube.Forward(w, r, serverAddress.Load().(string), 8080)
	})
	mux.Handle("/", proxy)
	apiProxy := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+kubeToken {
			http.Error(w, "wrong kube identity", 403)
			return
		}
		r.Header.Del("Authorization")
		mux.ServeHTTP(w, r)
	}))
	defer apiProxy.Close()
	conf := kcfg.NewConfig()
	conf.CurrentContext = "unavailable"
	conf.Clusters["local"] = &kcfg.Cluster{Server: apiProxy.URL, CertificateAuthorityData: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: apiProxy.Certificate().Raw})}
	conf.Clusters["unavailable"] = &kcfg.Cluster{Server: "https://127.0.0.1:1"}
	conf.AuthInfos["test"] = &kcfg.AuthInfo{Token: kubeToken}
	conf.Contexts["selected"] = &kcfg.Context{Cluster: "local", Namespace: ns, AuthInfo: "test"}
	conf.Contexts["unavailable"] = &kcfg.Context{Cluster: "unavailable", Namespace: "other"}
	kubeFile := filepath.Join(dir, "kube")
	require.NoError(t, clientcmd.WriteToFile(*conf, kubeFile))
	t.Setenv("KUBECONFIG", kubeFile)
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("ARGOCD_CLI_CONFIG", filepath.Join(dir, "registry"))
	run := func(args ...string) string {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 35*time.Second)
		defer cancel()
		out, err := exec.CommandContext(ctx, bin, args...).CombinedOutput()
		require.NoError(t, err, "%s", out)
		return string(out)
	}
	report := filepath.Join(dir, "report.json")
	base := []string{"admin", "app", "get-reconcile-results", report, "--kubeconfig", kubeFile, "--context", "selected", "--o", "json", "--application", app.Name}
	run(base...)
	read := func() map[string]any {
		t.Helper()
		b, err := os.ReadFile(report)
		require.NoError(t, err)
		var data struct{ Applications []map[string]any }
		require.NoError(t, json.Unmarshal(b, &data))
		require.Len(t, data.Applications, 1)
		return data.Applications[0]
	}
	require.Equal(t, "example", read()["name"])
	for _, extra := range [][]string{{"--l", "fixture=absent"}, {"--l", "fixture=absent", "--refresh"}} {
		out, err := exec.CommandContext(ctx, bin, append(base, extra...)...).CombinedOutput()
		require.Error(t, err)
		require.Contains(t, string(out), "no application matches")
	}

	refreshArgs := append(base, "--refresh", "--repo-server", strings.TrimPrefix(remote.URL, "https://"))
	require.Empty(t, run(refreshArgs...))
	result := read()
	require.Positive(t, service.calls.Load())
	require.Equal(t, "OutOfSync", result["sync"].(map[string]any)["status"], "%+v", result)
	require.Contains(t, run(append(refreshArgs, "--loglevel", "info")...), "Comparing app state")
	// The Service's metadata labels and its pod selector can differ.
	serviceSpec := v1.ServiceSpec{Selector: map[string]string{"app.kubernetes.io/name": "argocd-repo-server"}, Ports: []v1.ServicePort{{Port: 8081}}}
	serviceLabels := map[string]string{"app.kubernetes.io/component": "repo-server", "app.kubernetes.io/name": "service-only"}
	addRepoService := func(name string) {
		t.Helper()
		_, err := k.CoreV1().Services(ns).Create(ctx, &v1.Service{ObjectMeta: meta.ObjectMeta{Name: name, Labels: serviceLabels}, Spec: serviceSpec}, meta.CreateOptions{})
		require.NoError(t, err)
	}
	addRepoService("repo")
	auto := append(base, "--refresh")
	run(auto...)
	require.Equal(t, "OutOfSync", read()["sync"].(map[string]any)["status"])
	addRepoService("other-repo")
	run(auto...)
	ambiguous := read()
	require.Equal(t, "Unknown", ambiguous["sync"].(map[string]any)["status"])
	require.Contains(t, fmt.Sprint(ambiguous["conditions"]), "multiple repo-server Services")
	run(append(auto, "--repo-server-name", "argocd-repo-server")...)
	require.Equal(t, "OutOfSync", read()["sync"].(map[string]any)["status"])
	require.NoError(t, k.CoreV1().Services(ns).Delete(ctx, "other-repo", meta.DeleteOptions{}))
	after, err := sv.Applications(ns).Get(ctx, app.Name, meta.GetOptions{})
	require.NoError(t, err)
	require.Equal(t, app.ResourceVersion, after.ResourceVersion)
	_, err = k.CoreV1().ConfigMaps(ns).Get(ctx, "desired", meta.GetOptions{})
	require.True(t, apierrors.IsNotFound(err))

	dctx, cancel := context.WithTimeout(ctx, 35*time.Second)
	defer cancel()
	dashboardURL := func(binary string, extra ...string) string {
		t.Helper()
		args := append([]string{"admin", "dashboard", "--context", "selected", "--port", "0"}, extra...)
		dashboard := exec.CommandContext(dctx, binary, args...)
		var log bytes.Buffer
		dashboard.Stderr = &log
		output, err := dashboard.StdoutPipe()
		require.NoError(t, err)
		require.NoError(t, dashboard.Start())
		t.Cleanup(func() { cancel(); dashboard.Wait() })
		line, err := bufio.NewReader(output).ReadString('\n')
		if err != nil {
			dashboard.Wait()
			t.Fatalf("dashboard startup: %v: %s", err, log.String())
		}
		return strings.TrimSpace(strings.TrimPrefix(line, "Argo CD UI is available at "))
	}
	addr := dashboardURL(bin)
	parsed, err := url.Parse(addr)
	require.NoError(t, err)
	deployed := httputil.NewSingleHostReverseProxy(parsed)
	deployed.Director = func(r *http.Request) { r.URL.Scheme = parsed.Scheme; r.URL.Host = parsed.Host; r.Host = parsed.Host }
	deployedServer := httptest.NewServer(deployed)
	defer deployedServer.Close()
	serverAddress.Store(deployedServer.Listener.Addr().String())
	connectedBin := os.Getenv("PRODUCT_NATIVE_BINARY")
	require.NotEmpty(t, connectedBin)
	connected := dashboardURL(connectedBin, "--plaintext")
	for _, addr := range []string{addr, connected} {
		denied, err := http.NewRequestWithContext(dctx, http.MethodGet, addr+"/api/version", nil)
		require.NoError(t, err)
		denied.Host = "wrong.invalid"
		deniedResp, err := http.DefaultClient.Do(denied)
		require.NoError(t, err)
		deniedResp.Body.Close()
		require.Equal(t, http.StatusForbidden, deniedResp.StatusCode)

		for _, path := range []string{"/", "/api/version", "/api/v1/projects/default"} {
			req, err := http.NewRequestWithContext(dctx, http.MethodGet, addr+path, nil)
			require.NoError(t, err)
			res, err := http.DefaultClient.Do(req)
			require.NoError(t, err)
			body, e := io.ReadAll(res.Body)
			res.Body.Close()
			require.NoError(t, e)
			require.Equal(t, 200, res.StatusCode, "%s", body)
			require.NotEmpty(t, body)
			if path == "/api/version" {
				var version struct{ Version string }
				require.NoError(t, json.Unmarshal(body, &version))
				require.NotEmpty(t, version.Version)
			}
		}
	}
	file := filepath.Join(dir, "argocd.yaml")
	run("login", "--core", "--kube-context", "selected", "--config", file)
	out := run("proj", "get", "default", "--config", file, "-o", "json")
	require.Contains(t, out, `"default"`)
}
