package commands

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	accountapi "github.com/argoproj/argo-cd/v3/pkg/apiclient/account"
	appapi "github.com/argoproj/argo-cd/v3/pkg/apiclient/application"
	setapi "github.com/argoproj/argo-cd/v3/pkg/apiclient/applicationset"
	gpgapi "github.com/argoproj/argo-cd/v3/pkg/apiclient/gpgkey"
	projectapi "github.com/argoproj/argo-cd/v3/pkg/apiclient/project"
	api "github.com/argoproj/argo-cd/v3/pkg/apiclient/session"
	settingsapi "github.com/argoproj/argo-cd/v3/pkg/apiclient/settings"
	versionapi "github.com/argoproj/argo-cd/v3/pkg/apiclient/version"
	appv1 "github.com/argoproj/argo-cd/v3/pkg/apis/application/v1alpha1"
	accountserver "github.com/argoproj/argo-cd/v3/server/account"
	"github.com/argoproj/argo-cd/v3/server/rbacpolicy"
	sessionserver "github.com/argoproj/argo-cd/v3/server/session"
	versionserver "github.com/argoproj/argo-cd/v3/server/version"
	grpcutil "github.com/argoproj/argo-cd/v3/util/grpc"
	"github.com/argoproj/argo-cd/v3/util/password"
	sessionmgr "github.com/argoproj/argo-cd/v3/util/session"
	"github.com/argoproj/argo-cd/v3/util/settings"
	"github.com/grpc-ecosystem/grpc-gateway/runtime"
	"github.com/improbable-eng/grpc-web/go/grpcweb"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

// These spies receive the decoded requests through the official generated gateway.
type productApps struct {
	syncs, uploads atomic.Int32
	appapi.UnimplementedApplicationServiceServer
	t                                                                *testing.T
	patches, stops, resourceUpdates, resourceDeletes                 atomic.Int32
	actionAttempts, oldActions                                       atomic.Int32
	rollbacks, deletions, reconnects, refreshes, editSpecs, approved atomic.Int32
}

func (s *productApps) Get(_ context.Context, req *appapi.ApplicationQuery) (*appv1.Application, error) {
	if strings.HasPrefix(req.GetName(), "sync-") {
		require.Equal(s.t, "ns", req.GetAppNamespace())
		if req.GetName() == "sync-blocking" {
			return s.lifecycleApp(req), nil
		}
		return productSyncFixture(req.GetName()), nil
	}
	if req.GetName() == "local-app" {
		require.Equal(s.t, "ns", req.GetAppNamespace())
		return &appv1.Application{ObjectMeta: meta.ObjectMeta{Name: "local-app", Namespace: "ns"}, Spec: appv1.ApplicationSpec{Project: "local-proj", Source: &appv1.ApplicationSource{Path: "."}, Destination: appv1.ApplicationDestination{Name: "work", Namespace: "delivery"}}}, nil
	}
	if strings.HasPrefix(req.GetName(), "manifest-") {
		require.Equal(s.t, "ns", req.GetAppNamespace())
		return nil, status.Error(codes.PermissionDenied, "application unavailable")
	}
	if strings.HasPrefix(req.GetName(), "life-") {
		require.Equal(s.t, "ns", req.GetAppNamespace())
		return s.lifecycleApp(req), nil
	}
	if req.GetName() == "read-app" {
		require.Equal(s.t, "ns", req.GetAppNamespace())
		return productReadApp(), nil
	}
	require.Equal(s.t, "demo", req.GetName())
	require.Equal(s.t, "ns", req.GetAppNamespace())
	return &appv1.Application{ObjectMeta: meta.ObjectMeta{Name: req.GetName(), Namespace: req.GetAppNamespace()}, Status: appv1.ApplicationStatus{History: appv1.RevisionHistories{
		{ID: 9007199254740993, DeployedAt: meta.NewTime(time.Unix(100000, 0)), Source: appv1.ApplicationSource{RepoURL: "repo", TargetRevision: "main"}, Revision: "12345678"},
	}}}, nil
}

func (s *productApps) PodLogs(q *appapi.ApplicationPodLogsQuery, stream appapi.ApplicationService_PodLogsServer) error {
	require.Equal(s.t, "demo", q.GetName())
	require.Equal(s.t, "ns", q.GetAppNamespace())
	require.Equal(s.t, "worker", q.GetContainer())
	require.EqualValues(s.t, 12, q.GetTailLines())
	require.True(s.t, q.GetFollow())
	send := func(msg string, last bool) error {
		return stream.Send(&appapi.LogEntry{Content: &msg, Last: &last, PodName: new("pod"), TimeStamp: &meta.Time{}, TimeStampStr: new("")})
	}
	if q.GetSinceSeconds() == 25 {
		if err := send("first", false); err != nil {
			return err
		}
		return status.Error(codes.Unavailable, "reconnect")
	}
	require.EqualValues(s.t, 1, q.GetSinceSeconds())
	if err := send("second", false); err != nil {
		return err
	}
	return send("end", true)
}

func (s *productApps) List(_ context.Context, q *appapi.ApplicationQuery) (*appv1.ApplicationList, error) {
	if q.GetSelector() == "pipeline=sync" {
		require.Equal(s.t, []string{"ops"}, q.Projects)
		return &appv1.ApplicationList{Items: []appv1.Application{*productSyncFixture("sync-alpha"), *productSyncFixture("sync-beta")}}, nil
	}
	if q.GetSelector() == "for=deletion" {
		require.Equal(s.t, "ns", q.GetAppNamespace())
		return &appv1.ApplicationList{Items: []appv1.Application{{ObjectMeta: meta.ObjectMeta{Name: "life-delete-selector", Namespace: "ns"}}}}, nil
	}
	require.Equal(s.t, "team=demo", q.GetSelector())
	require.Equal(s.t, "ns", q.GetAppNamespace())
	return &appv1.ApplicationList{Items: []appv1.Application{{ObjectMeta: meta.ObjectMeta{
		Name: "demo", Namespace: "ns", Generation: 9007199254740993,
		CreationTimestamp: meta.NewTime(time.Date(2025, 1, 2, 0, 0, 0, 0, time.UTC)),
		Labels:            map[string]string{"team": "demo"},
	}}}}, nil
}

func (s *productApps) Patch(_ context.Context, req *appapi.ApplicationPatchRequest) (*appv1.Application, error) {
	s.patches.Add(1)
	require.Equal(s.t, "demo", req.GetName())
	require.Equal(s.t, "ns", req.GetAppNamespace())
	require.Equal(s.t, "merge", req.GetPatchType())
	require.JSONEq(s.t, `{"spec":{"project":"demo"}}`, req.GetPatch())
	return &appv1.Application{ObjectMeta: meta.ObjectMeta{Name: req.GetName(), Namespace: req.GetAppNamespace()}}, nil
}

func (s *productApps) ResourceTree(_ context.Context, q *appapi.ResourcesQuery) (*appv1.ApplicationTree, error) {
	require.Equal(s.t, "ns", q.GetAppNamespace())
	if q.GetApplicationName() == "read-app" {
		require.Contains(s.t, []string{"", "ops"}, q.GetProject())
		return productReadTree(), nil
	}
	require.Equal(s.t, "demo", q.GetApplicationName())
	return &appv1.ApplicationTree{Nodes: []appv1.ResourceNode{{ResourceRef: appv1.ResourceRef{Group: "apps", Kind: "Deployment", Version: "v1", Namespace: "workloads", Name: "worker"}}}}, nil
}

const workloadFixture = `{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"namespace":"workloads","name":"worker","managedFields":[{"manager":"controller"}]},"spec":{"template":{"spec":{"containers":[{"name":"worker","image":"image","other":"skip"}]}}},"status":{"observedGeneration":9007199254740993}}`

func (s *productApps) GetResource(_ context.Context, q *appapi.ApplicationResourceRequest) (*appapi.ApplicationResourceResponse, error) {
	require.Equal(s.t, []string{"ns", "demo", "workloads", "worker", "apps", "v1", "Deployment", "demo"}, []string{q.GetAppNamespace(), q.GetName(), q.GetNamespace(), q.GetResourceName(), q.GetGroup(), q.GetVersion(), q.GetKind(), q.GetProject()})
	return &appapi.ApplicationResourceResponse{Manifest: new(workloadFixture)}, nil
}

func (s *productApps) ManagedResources(_ context.Context, q *appapi.ResourcesQuery) (*appapi.ManagedResourcesResponse, error) {
	if strings.HasPrefix(q.GetApplicationName(), "sync-") {
		return productSyncResources(q.GetApplicationName()), nil
	}
	require.Equal(s.t, "ns", q.GetAppNamespace())
	if q.GetApplicationName() == "read-app" {
		return &appapi.ManagedResourcesResponse{Items: []*appv1.ResourceDiff{{Group: "apps", Kind: "Deployment", Name: "worker", Namespace: "workloads", LiveState: workloadFixture, TargetState: strings.ReplaceAll(workloadFixture, "worker", "updated-worker")}}}, nil
	}
	require.Equal(s.t, "demo", q.GetApplicationName())
	return &appapi.ManagedResourcesResponse{Items: []*appv1.ResourceDiff{{LiveState: "null"}, {LiveState: workloadFixture}, {LiveState: strings.ReplaceAll(workloadFixture, "worker", "another")}}}, nil
}

func (s *productApps) PatchResource(_ context.Context, q *appapi.ApplicationResourcePatchRequest) (*appapi.ApplicationResourceResponse, error) {
	require.Equal(s.t, []string{"ns", "demo", "workloads", "worker", "apps", "v1", "Deployment", "demo"}, []string{q.GetAppNamespace(), q.GetName(), q.GetNamespace(), q.GetResourceName(), q.GetGroup(), q.GetVersion(), q.GetKind(), q.GetProject()})
	require.Equal(s.t, "application/merge-patch+json", q.GetPatchType())
	require.JSONEq(s.t, `{"spec":{"replicas":2}}`, q.GetPatch())
	s.resourceUpdates.Add(1)
	return &appapi.ApplicationResourceResponse{Manifest: new(workloadFixture)}, nil
}

func (s *productApps) DeleteResource(_ context.Context, q *appapi.ApplicationResourceDeleteRequest) (*appapi.ApplicationResponse, error) {
	require.True(s.t, q.GetOrphan())
	require.False(s.t, q.GetForce())
	require.Equal(s.t, []string{"ns", "demo", "workloads", "apps", "v1", "Deployment", "demo"}, []string{q.GetAppNamespace(), q.GetName(), q.GetNamespace(), q.GetGroup(), q.GetVersion(), q.GetKind(), q.GetProject()})
	require.Contains(s.t, []string{"worker", "another"}, q.GetResourceName())
	s.resourceDeletes.Add(1)
	return &appapi.ApplicationResponse{}, nil
}

func (s *productApps) ListResourceActions(_ context.Context, q *appapi.ApplicationResourceRequest) (*appapi.ResourceActionsListResponse, error) {
	require.Equal(s.t, "demo", q.GetName())
	require.Equal(s.t, "ns", q.GetAppNamespace())
	return &appapi.ResourceActionsListResponse{Actions: []*appv1.ResourceAction{{Name: "restart", Disabled: false}}}, nil
}

func (s *productApps) RunResourceActionV2(_ context.Context, q *appapi.ResourceActionRunRequestV2) (*appapi.ApplicationResponse, error) {
	require.Equal(s.t, []string{"ns", "demo", "workloads", "worker", "apps", "v1", "Deployment"}, []string{q.GetAppNamespace(), q.GetName(), q.GetNamespace(), q.GetResourceName(), q.GetGroup(), q.GetVersion(), q.GetKind()})
	s.actionAttempts.Add(1)
	switch q.GetAction() {
	case "legacy":
		return nil, status.Error(codes.Unimplemented, "method unavailable")
	case "denied":
		return nil, status.Error(codes.PermissionDenied, "action denied")
	default:
		return &appapi.ApplicationResponse{}, nil
	}
}

func (s *productApps) RunResourceAction(_ context.Context, q *appapi.ResourceActionRunRequest) (*appapi.ApplicationResponse, error) {
	require.Equal(s.t, "legacy", q.GetAction())
	require.Equal(s.t, "worker", q.GetResourceName())
	s.oldActions.Add(1)
	return &appapi.ApplicationResponse{}, nil
}

func (s *productApps) TerminateOperation(_ context.Context, req *appapi.OperationTerminateRequest) (*appapi.OperationTerminateResponse, error) {
	s.stops.Add(1)
	require.Equal(s.t, "ns", req.GetAppNamespace())
	require.Equal(s.t, "demo", req.GetName())
	return &appapi.OperationTerminateResponse{}, nil
}

type productProjects struct {
	projectapi.UnimplementedProjectServiceServer
	t                                                        *testing.T
	calls, updates, deletes, ruleUpdates                     atomic.Int32
	roleUpdates, createdTokens, deletedTokens, windowUpdates atomic.Int32
	integrityUpdates                                         atomic.Int32
}

func (s *productProjects) Get(_ context.Context, q *projectapi.ProjectQuery) (*appv1.AppProject, error) {
	if q.Name == "local-proj" {
		return &appv1.AppProject{ObjectMeta: meta.ObjectMeta{Name: "local-proj"}}, nil
	}
	if q.Name == "integrity" {
		return productIntegrityProject(), nil
	}
	if q.Name == "windows" {
		return productWindowProject(), nil
	}
	if q.Name == "roles" {
		return productRoleProject(), nil
	}
	if q.Name == "dest-rules" {
		return &appv1.AppProject{ObjectMeta: meta.ObjectMeta{Name: q.Name, ResourceVersion: "60"}, Spec: appv1.AppProjectSpec{Destinations: []appv1.ApplicationDestination{{Server: "https://old.invalid", Namespace: "ns"}}, OrphanedResources: &appv1.OrphanedResourcesMonitorSettings{Warn: new(false), Ignore: []appv1.OrphanedResourceKey{{Kind: "Service", Name: "old"}}}, DestinationServiceAccounts: []appv1.ApplicationDestinationServiceAccount{{Server: "https://old.invalid", Namespace: "ns", DefaultServiceAccount: "ops:old"}}}}, nil
	}
	if q.Name == "rules" {
		return &appv1.AppProject{ObjectMeta: meta.ObjectMeta{Name: q.Name, ResourceVersion: "59"}, Spec: appv1.AppProjectSpec{SourceRepos: []string{"https://example.invalid/one.git"}, SourceNamespaces: []string{"build"}}}, nil
	}
	return &appv1.AppProject{ObjectMeta: meta.ObjectMeta{Name: q.Name, Generation: 9007199254740993, ResourceVersion: "47", CreationTimestamp: meta.NewTime(time.Unix(10, 0))}, Spec: appv1.AppProjectSpec{SourceRepos: []string{"repo"}}}, nil
}
func (s *productProjects) GetDetailedProject(ctx context.Context, q *projectapi.ProjectQuery) (*projectapi.DetailedProjectsResponse, error) {
	project, _ := s.Get(ctx, q)
	return &projectapi.DetailedProjectsResponse{Project: project, Repositories: []*appv1.Repository{{Repo: "scoped"}}}, nil
}
func (s *productProjects) List(ctx context.Context, _ *projectapi.ProjectQuery) (*appv1.AppProjectList, error) {
	p, _ := s.Get(ctx, &projectapi.ProjectQuery{Name: "demo"})
	return &appv1.AppProjectList{Items: []appv1.AppProject{*p}}, nil
}
func (s *productProjects) Update(_ context.Context, q *projectapi.ProjectUpdateRequest) (*appv1.AppProject, error) {
	if q.Project.Name == "edit-proj" {
		require.Equal(s.t, "edited", q.Project.Spec.Description)
		require.Equal(s.t, "47", q.Project.ResourceVersion)
		return q.Project, nil
	}
	if q.Project.Name == "integrity" {
		s.checkIntegrityUpdate(q.Project)
		return q.Project, nil
	}
	if q.Project.Name == "windows" {
		s.checkWindowUpdate(q.Project)
		return q.Project, nil
	}
	if q.Project.Name == "roles" {
		s.checkRoleUpdate(q.Project)
		return q.Project, nil
	}
	if q.Project.Name == "dest-rules" {
		require.Equal(s.t, "60", q.Project.ResourceVersion)
		spec := q.Project.Spec
		switch {
		case len(spec.Destinations) == 2:
			require.Equal(s.t, "cluster", spec.Destinations[1].Name)
		case len(spec.DestinationServiceAccounts) == 2:
			require.Equal(s.t, "ops:new", spec.DestinationServiceAccounts[1].DefaultServiceAccount)
		case len(spec.OrphanedResources.Ignore) == 2:
			require.Equal(s.t, "new-*", spec.OrphanedResources.Ignore[1].Name)
		default:
			require.True(s.t, len(spec.Destinations) == 0 || len(spec.OrphanedResources.Ignore) == 0 || len(spec.DestinationServiceAccounts) == 0)
		}
		require.NotNil(s.t, spec.OrphanedResources.Warn)
		require.False(s.t, *spec.OrphanedResources.Warn)
		s.ruleUpdates.Add(1)
		return q.Project, nil
	}
	if q.Project.Name == "rules" {
		require.Equal(s.t, "59", q.Project.ResourceVersion)
		spec := q.Project.Spec
		switch {
		case len(spec.ClusterResourceWhitelist) == 1:
			require.Equal(s.t, "team-*", spec.ClusterResourceWhitelist[0].Name)
		case len(spec.NamespaceResourceBlacklist) == 1:
			require.Equal(s.t, "Pod", spec.NamespaceResourceBlacklist[0].Kind)
		case len(spec.SourceRepos) == 2:
			require.Equal(s.t, "another", spec.SourceRepos[1])
		case len(spec.SourceNamespaces) == 0:
			require.Equal(s.t, []string{"https://example.invalid/one.git"}, spec.SourceRepos)
		default:
			s.t.Error("unexpected project rule update")
		}
		s.ruleUpdates.Add(1)
		return q.Project, nil
	}
	s.updates.Add(1)
	require.Equal(s.t, "demo", q.Project.Name)
	require.Equal(s.t, "47", q.Project.ResourceVersion)
	require.EqualValues(s.t, 9007199254740993, q.Project.Generation)
	require.Equal(s.t, int64(10), q.Project.CreationTimestamp.Unix())
	require.Equal(s.t, []string{"repo"}, q.Project.Spec.SourceRepos)
	require.Equal(s.t, "release", q.Project.Spec.Description)
	require.Equal(s.t, "team-*", q.Project.Spec.ClusterResourceWhitelist[0].Name)
	return q.Project, nil
}
func (s *productProjects) Delete(_ context.Context, q *projectapi.ProjectQuery) (*projectapi.EmptyResponse, error) {
	s.deletes.Add(1)
	require.Equal(s.t, "demo", q.Name)
	return &projectapi.EmptyResponse{}, nil
}

type productKeys struct {
	gpgapi.UnimplementedGPGKeyServiceServer
	t              *testing.T
	added, removed atomic.Int32
}

func (s *productKeys) List(context.Context, *gpgapi.GnuPGPublicKeyQuery) (*appv1.GnuPGPublicKeyList, error) {
	return &appv1.GnuPGPublicKeyList{Items: []appv1.GnuPGPublicKey{{KeyID: "key", SubType: "rsa", Owner: "demo"}, {KeyID: productSigningKey}}}, nil
}
func (s *productKeys) Get(_ context.Context, q *gpgapi.GnuPGPublicKeyQuery) (*appv1.GnuPGPublicKey, error) {
	require.Equal(s.t, "key", q.KeyID)
	return &appv1.GnuPGPublicKey{KeyID: q.KeyID, Fingerprint: "demo"}, nil
}
func (s *productKeys) Create(_ context.Context, q *gpgapi.GnuPGPublicKeyCreateRequest) (*gpgapi.GnuPGPublicKeyCreateResponse, error) {
	require.Equal(s.t, "disposable public data", q.GetPublickey().KeyData)
	s.added.Add(1)
	return &gpgapi.GnuPGPublicKeyCreateResponse{Created: &appv1.GnuPGPublicKeyList{Items: []appv1.GnuPGPublicKey{{KeyID: "key"}}}, Skipped: []string{"duplicate"}}, nil
}
func (s *productKeys) Delete(_ context.Context, q *gpgapi.GnuPGPublicKeyQuery) (*gpgapi.GnuPGPublicKeyResponse, error) {
	require.Equal(s.t, "key", q.KeyID)
	s.removed.Add(1)
	return &gpgapi.GnuPGPublicKeyResponse{}, nil
}

func (s *productProjects) Create(_ context.Context, q *projectapi.ProjectCreateRequest) (*appv1.AppProject, error) {
	s.calls.Add(1)
	require.Equal(s.t, "demo", q.Project.Name)
	require.True(s.t, q.Upsert)
	return q.Project, nil
}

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
	var logins atomic.Int32
	rpc := grpc.NewServer(grpc.UnaryInterceptor(func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
		if _, ok := req.(*api.SessionCreateRequest); ok {
			logins.Add(1)
		}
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
	sessionService := sessionserver.NewServer(mgr, settingsMgr, nil, rbacpolicy.NewRBACPolicyEnforcer(nil, nil), nil)
	api.RegisterSessionServiceServer(rpc, sessionService)
	versionService := versionserver.NewServer(nil, func() (bool, error) { return false, nil })
	versionapi.RegisterVersionServiceServer(rpc, versionService)
	web := grpcweb.WrapServer(rpc)
	gateway := runtime.NewServeMux(runtime.WithMarshalerOption(runtime.MIMEWildcard, new(grpcutil.JSONMarshaler)))
	require.NoError(t, api.RegisterSessionServiceHandlerServer(t.Context(), gateway, sessionService))
	require.NoError(t, versionapi.RegisterVersionServiceHandlerServer(t.Context(), gateway, versionService))
	apps, projects := &productApps{t: t}, &productProjects{t: t}
	keys := &productKeys{t: t}
	gpgapi.RegisterGPGKeyServiceServer(rpc, keys)
	require.NoError(t, gpgapi.RegisterGPGKeyServiceHandlerServer(t.Context(), gateway, keys))
	accounts := accountserver.NewServer(mgr, settingsMgr, nil, "argocd")
	accountapi.RegisterAccountServiceServer(rpc, accounts)
	require.NoError(t, accountapi.RegisterAccountServiceHandlerServer(t.Context(), gateway, accounts))
	settingsAPI := &productReadSettings{}
	settingsapi.RegisterSettingsServiceServer(rpc, settingsAPI)
	require.NoError(t, settingsapi.RegisterSettingsServiceHandlerServer(t.Context(), gateway, settingsAPI))
	repos := productRegisterRepos(t, rpc, gateway)
	clusters := productRegisterClusters(t, rpc, gateway)
	testRegistration := productClusterRegistration(t, clusters)
	certs := productRegisterCerts(t, rpc, gateway)
	sets := &productSets{t: t}
	setapi.RegisterApplicationSetServiceServer(rpc, sets)
	appapi.RegisterApplicationServiceServer(rpc, apps)
	projectapi.RegisterProjectServiceServer(rpc, projects)
	// grpc-gateway's in-process registration handles unary RPCs only.
	localRPC := bufconn.Listen(1 << 20)
	go rpc.Serve(localRPC)
	defer localRPC.Close()
	channel, err := grpc.NewClient("passthrough:///fixture", grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return localRPC.DialContext(ctx) }))
	require.NoError(t, err)
	defer channel.Close()
	require.NoError(t, setapi.RegisterApplicationSetServiceHandler(t.Context(), gateway, channel))
	require.NoError(t, appapi.RegisterApplicationServiceHandler(t.Context(), gateway, channel))
	require.NoError(t, projectapi.RegisterProjectServiceHandlerServer(t.Context(), gateway, projects))
	var restOnly, webOnly atomic.Bool
	serv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if restOnly.Load() {
			ctx := r.Context()
			if value, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
				if claims, _, err := mgr.Parse(value); err == nil {
					ctx = context.WithValue(ctx, "claims", claims)
				}
			}
			if r.URL.RawPath != "" && (strings.HasPrefix(r.URL.Path, "/api/v1/repositories/") || strings.HasPrefix(r.URL.Path, "/api/v1/repocreds/") || strings.HasPrefix(r.URL.Path, "/api/v1/clusters/")) {
				r.URL.Path = r.URL.RawPath
			}
			gateway.ServeHTTP(w, r.WithContext(ctx))
			return
		}
		if webOnly.Load() && !web.IsGrpcWebRequest(r) {
			w.WriteHeader(http.StatusUnsupportedMediaType)
			return
		}
		web.ServeHTTP(w, r)
	}))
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
	runBinary := func(binary string, ok bool, input string, args ...string) string {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		defer cancel()
		c := exec.CommandContext(ctx, binary, args...)
		c.Stdin = strings.NewReader(input + "\n")
		out, err := c.CombinedOutput()
		if strings.Contains(string(out), pass) || (input != "" && strings.Contains(string(out), input)) {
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
	run := func(ok bool, input string, args ...string) string {
		t.Helper()
		return runBinary(bin, ok, input, args...)
	}
	run(true, "", "config", "set", "credential-store", "file", "--allow-plaintext")
	run(true, "", "profile", "add", "a", "--url", serv.URL)
	run(false, rand.Text(), "--profile", "a", "login", serv.Listener.Addr().String(), "--insecure", "--skip-test-tls", "--username", "admin")
	run(true, pass, "--profile", "a", "login", serv.Listener.Addr().String(), "--insecure", "--skip-test-tls", "--username", "admin")
	require.Contains(t, run(true, "", "--profile", "a", "auth", "check"), "admin")
	require.Contains(t, run(true, "", "--profile", "a", "version", "--upstream", "--short"), "argocd-server:")
	run(true, pass, "--profile", "a", "auth", "login")
	token, err := mgr.Create("admin:login", 300, rand.Text())
	require.NoError(t, err)
	expired, err := mgr.Create("admin:login", 1, rand.Text())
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
	enroll := []string{"--profile", "b", "auth", "set-password", "--username", "admin", "--password-stdin"}
	beforeTLS := logins.Load()
	run(false, pass, "--profile", "a", "auth", "set-password", "--username", "admin", "--password-stdin", "--timeout-seconds", "2")
	require.Equal(t, beforeTLS, logins.Load())
	run(true, pass, enroll...)
	run(false, rand.Text(), enroll...)
	store := productStore{Path: os.Getenv("ARGOCD_CLI_CONFIG")}
	expire := func() {
		t.Helper()
		ref, cfg, err := store.readConfig("b")
		require.NoError(t, err)
		time.Sleep(time.Until(productExpiry(expired)))
		cfg.Users[0]["auth-token"] = expired
		require.NoError(t, store.put("b", cfg, &ref, false, ""))
	}
	expire()
	before := logins.Load()
	require.Contains(t, run(true, "", "--profile", "b", "auth", "status"), "expired")
	run(true, "", "--profile", "b", "doctor", "--no-update-check")
	require.Contains(t, run(true, "", "--profile", "a", "auth", "check"), "admin")
	require.Equal(t, before, logins.Load())
	t.Run("concurrent renewal", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
		defer cancel()
		var commands [3]*exec.Cmd
		var output [3]bytes.Buffer
		for i := range commands {
			c := exec.CommandContext(ctx, bin, "--profile", "b", "account", "get-user-info")
			c.Stdout = &output[i]
			require.NoError(t, c.Start())
			commands[i] = c
		}
		for i, c := range commands {
			require.NoError(t, c.Wait())
			require.True(t, strings.Contains(output[i].String(), "admin") && !strings.Contains(output[i].String(), pass))
		}
	})
	require.Contains(t, run(true, "", "--profile", "b", "auth", "check"), "admin")
	require.Equal(t, before+1, logins.Load())
	expire()
	require.Contains(t, run(true, "", "--profile", "b", "auth", "check"), "admin")
	require.Equal(t, before+2, logins.Load())
	run(true, token, "--profile", "b", "auth", "set-token", "--token-stdin")
	require.NotContains(t, run(true, "", "--profile", "b", "auth", "status"), "autoRenew")
	expire()
	run(false, "", "--profile", "b", "auth", "check")
	require.Equal(t, before+2, logins.Load())
	run(true, pass, enroll...)
	run(true, "", "--profile", "b", "auth", "logout")
	require.NotContains(t, run(true, "", "--profile", "b", "auth", "status"), "autoRenew")
	run(false, "", "--profile", "b", "auth", "check")
	require.Contains(t, run(true, "", "--profile", "a", "auth", "check"), "admin")

	run(false, "", "--profile", "unknown", "auth", "check")

	// Agents may receive both streams together. Successful fallback must leave a single JSON result.
	webOnly.Store(true)
	require.True(t, json.Valid([]byte(run(true, token, "--profile", "b", "auth", "set-token", "--token-stdin"))))
	require.JSONEq(t, `{"name":"b","loggedIn":true,"username":"admin"}`, run(true, "", "--profile", "b", "auth", "check", "--raw"))
	require.True(t, json.Valid([]byte(run(true, "", "--profile", "b", "account", "get-user-info", "-o", "json"))))
	require.Contains(t, run(true, "", "--profile", "b", "--loglevel", "debug", "account", "get-user-info"), "Connected using gRPC-Web")
	require.Contains(t, run(false, rand.Text(), "--profile", "b", "auth", "set-token", "--token-stdin"), "anonymous identity")
	// A REST-only ingress rejects every upstream gRPC and gRPC-Web method path.
	require.Equal(t, "ns/demo", strings.TrimSpace(run(true, "", "--profile", "b", "--grpc-web", "app", "list", "-l", "team=demo", "-N", "ns", "-o", "name")))
	restOnly.Store(true)
	require.Equal(t, "ns/demo", strings.TrimSpace(run(true, "", "--profile", "b", "app", "list", "-l", "team=demo", "-N", "ns", "-o", "name")))
	run(true, "", "--profile", "b", "proj", "create", "demo", "--upsert")
	require.EqualValues(t, 1, projects.calls.Load())
	require.Contains(t, run(true, "", "--profile", "b", "account", "whoami", "-o", "json"), "admin")
	run(true, token, "--profile", "b", "auth", "set-token", "--token-stdin")
	require.Contains(t, run(true, "", "--profile", "b", "auth", "check"), "admin")
	run(false, rand.Text(), "--profile", "b", "auth", "set-token", "--token-stdin")
	run(true, pass, enroll...)
	expire()
	require.Contains(t, run(true, "", "--profile", "b", "auth", "check"), "admin")

	slim := os.Getenv("PRODUCT_NATIVE_BINARY")
	require.NotEmpty(t, slim, "build both entry points for the native protocol checks")
	keyFile := filepath.Join(home, "public-key")
	require.NoError(t, os.WriteFile(keyFile, []byte("disposable public data"), 0600))
	manifest := filepath.Join(home, "project.yaml")
	require.NoError(t, os.WriteFile(manifest, []byte("apiVersion: argoproj.io/v1alpha1\nkind: AppProject\nmetadata:\n  name: demo\nspec:\n  sourceRepos: [repo]\n"), 0600))
	for _, ingress := range []string{"REST", "gRPC", "gRPC-Web"} {
		restOnly.Store(ingress == "REST")
		webOnly.Store(ingress == "gRPC-Web")
		for _, binary := range []string{slim, bin} {
			check := func(args ...string) string {
				t.Helper()
				return runBinary(binary, true, "", append([]string{"--profile", "b"}, args...)...)
			}
			if ingress == "gRPC-Web" {
				diagnostics := check("--loglevel", "debug", "--logformat", "text", "version", "--upstream", "--short")
				require.Equal(t, 1, strings.Count(diagnostics, "Connected using gRPC-Web"))
			}
			legacyPath := filepath.Join(t.TempDir(), "config")
			result := runBinary(binary, true, pass, "--config", legacyPath, "login", serv.Listener.Addr().String(), "--server-crt", ca, "--username", "admin", "--name", "fixture")
			require.Contains(t, result, "Context 'fixture' updated")
			require.Contains(t, runBinary(binary, true, pass, "--config", legacyPath, "relogin"), "logged in successfully")
			var shown struct{ Token, Username, Type string }
			require.NoError(t, json.Unmarshal([]byte(check("account", "session-token", "-o", "json")), &shown))
			require.True(t, shown.Token != "" && shown.Username == "admin" && shown.Type == "local")
			replacement := rand.Text()
			rotate := func(old, new string) {
				out := runBinary(binary, true, strings.Join([]string{old, new, new}, "\n"), "--profile", "b", "account", "update-password")
				require.True(t, strings.Contains(out, "Password updated") && !strings.Contains(out, new))
			}
			rotate(pass, replacement)
			rotate(replacement, pass)
			productTestAppSets(t, check)
			productTestAppReads(t, check)
			fail := func(args ...string) string {
				return runBinary(binary, false, "", append([]string{"--profile", "b"}, args...)...)
			}
			productTestSyncAndDiff(t, binary, ingress, apps, check, fail)
			productTestAppLifecycle(t, check, fail)
			productTestRepos(t, check, fail)
			productTestRoles(t, check, fail)
			productTestWindows(t, check, fail)
			productTestIntegrity(t, check, fail)
			productTestClusters(t, check, fail)
			testRegistration(check, fail)
			productTestEdits(t, check, fail)
			productTestCerts(t, check, fail, serv.Certificate().Raw)
			var versionInfo struct{ Client, Server map[string]string }
			require.NoError(t, json.Unmarshal([]byte(check("version", "--upstream", "--short", "-o", "json")), &versionInfo))
			require.NotEmpty(t, versionInfo.Client["argocd"])
			require.NotEmpty(t, versionInfo.Server["argocd-server"])
			require.Equal(t, "ns/demo\n", check("app", "list", "-l", "team=demo", "-N", "ns", "-o", "name"))
			raw := check("app", "list", "-l", "team=demo", "-N", "ns", "-o", "json")
			require.Contains(t, raw, "9007199254740993")
			require.Contains(t, raw, "2025-01-02T00:00:00Z")
			var list []appv1.Application
			require.NoError(t, json.Unmarshal([]byte(raw), &list))
			require.Equal(t, "demo", list[0].Labels["team"])
			require.Contains(t, check("app", "patch", "ns/demo", "--type", "merge", "--patch", `{"spec":{"project":"demo"}}`), "name: demo")
			require.Equal(t, "Application 'demo' operation terminating\n", check("app", "terminate-op", "demo", "-N", "ns"))
			require.Equal(t, "9007199254740993\n", check("app", "history", "ns/demo", "-o", "id"))
			require.Contains(t, check("app", "history", "ns/demo"), "main (1234567)")
			require.Equal(t, "first\nsecond\n", check("app", "logs", "ns/demo", "--follow", "--since-seconds", "25", "--tail", "12", "-c", "worker"))
			filtered := check("app", "get-resource", "ns/demo", "--kind", "Deployment", "--project", "demo", "-o", "json", "--filter-fields", "spec.template.spec.containers.name,spec.template.spec.containers.image,status.observedGeneration")
			require.JSONEq(t, `{"metadata":{"name":"worker"},"status":{"observedGeneration":9007199254740993},"spec":{"template":{"spec":{"containers":[{"name":"worker","image":"image"}]}}}}`, filtered)
			require.Contains(t, filtered, "9007199254740993")
			require.NotContains(t, check("app", "get-resource", "ns/demo", "--kind", "Deployment", "--project", "demo", "-o", "json"), "managedFields")
			require.Contains(t, check("app", "get-resource", "ns/demo", "--kind", "Deployment", "--project", "demo", "--show-managed-fields"), "metadata.managedFields[0].manager")
			require.Contains(t, runBinary(binary, false, "", "--profile", "b", "app", "delete-resource", "ns/demo", "--kind", "Deployment"), "--all")
			require.Contains(t, runBinary(binary, false, "", "--profile", "b", "app", "delete-resource", "ns/demo", "--kind", "Deployment", "--group="), "no matching resource")
			require.Contains(t, check("app", "patch-resource", "ns/demo", "--project", "demo", "--kind", "Deployment", "--resource-name", "worker", "--namespace", "workloads", "--patch", `{"spec":{"replicas":2}}`), "patched")
			require.Contains(t, runBinary(binary, true, "NO", "--profile", "b", "--prompts-enabled", "app", "delete-resource", "ns/demo", "--kind", "Deployment", "--resource-name", "worker"), "cancelled")
			require.Contains(t, check("app", "delete-resource", "ns/demo", "--kind", "Deployment", "--all", "--orphan", "--project", "demo"), "another")
			require.Contains(t, check("app", "actions", "list", "ns/demo", "-o", "json"), `"Kind": "Application"`)
			require.Contains(t, check("app", "actions", "list", "ns/demo", "--kind", "Deployment", "--resource-name", "worker"), "restart")
			require.Empty(t, check("app", "actions", "run", "ns/demo", "restart", "--kind", "Deployment", "--resource-name", "worker"))
			require.Contains(t, check("app", "actions", "run", "ns/demo", "legacy", "--kind", "Deployment", "--resource-name", "worker"), "falling back")
			runBinary(binary, false, "", "--profile", "b", "app", "actions", "run", "ns/demo", "denied", "--kind", "Deployment", "--resource-name", "worker")
			require.Contains(t, check("gpg", "list"), "RSA")
			require.Contains(t, check("gpg", "get", "key", "-o", "json"), `"fingerprint": "demo"`)
			require.Equal(t, "Created 1 key(s) from input file, and 1 key(s) were skipped because they exist already.\n", check("gpg", "add", "--from", keyFile))
			require.Equal(t, "Deleted key with key ID key\n", check("gpg", "rm", "key"))
			require.Equal(t, "", check("project", "create", "demo", "-f", manifest, "--upsert"))
			require.Equal(t, "", check("proj", "set", "demo", "--description", "release", "--allow-cluster-resource", "/Namespace/team-*"))
			require.Contains(t, check("proj", "get", "demo"), "scoped")
			require.Equal(t, "demo\n", check("proj", "list", "-o", "name"))
			require.Contains(t, check("proj", "allow-cluster-resource", "rules", "", "Namespace", "team-*"), "added to allowed cluster resources")
			require.Contains(t, check("proj", "deny-namespace-resource", "rules", "", "Pod"), "added to denied namespaced resources")
			require.Empty(t, check("proj", "deny-cluster-resource", "rules", "", "Namespace", "team-*"))
			require.Empty(t, check("proj", "allow-namespace-resource", "rules", "", "Pod"))
			require.Contains(t, check("proj", "add-source", "rules", "https://EXAMPLE.invalid/one"), "already allowed")
			require.Empty(t, check("proj", "add-source", "rules", "another"))
			require.Empty(t, check("proj", "remove-source-namespace", "rules", "build"))
			require.Empty(t, check("proj", "add-destination", "dest-rules", "cluster", "ns", "--name"))
			require.Empty(t, check("proj", "remove-destination", "dest-rules", "https://old.invalid", "ns"))
			require.Empty(t, check("proj", "add-destination-service-account", "dest-rules", "https://old.invalid", "ns", "new", "--service-account-namespace", "ops"))
			require.Empty(t, check("proj", "remove-destination-service-account", "dest-rules", "https://old.invalid", "ns", "ops:old"))
			require.Empty(t, check("proj", "add-orphaned-ignore", "dest-rules", "", "Service", "--name", "new-*"))
			require.Empty(t, check("proj", "remove-orphaned-ignore", "dest-rules", "", "Service", "--name", "old"))
			require.Equal(t, "", check("proj", "delete", "demo"))
		}
	}
	require.EqualValues(t, 12, certs.created.Load())
	require.EqualValues(t, 6, certs.deleted.Load())
	require.EqualValues(t, 6, clusters.registered.Load())
	require.EqualValues(t, 6, clusters.removed.Load())
	require.EqualValues(t, 6, clusters.updated.Load())
	require.EqualValues(t, 6, clusters.rotated.Load())
	require.EqualValues(t, 12, repos.creates.Load())
	require.EqualValues(t, 6, repos.checks.Load())
	require.EqualValues(t, 6, repos.templates.Load())
	require.EqualValues(t, 6, repos.deletes.Load())
	require.EqualValues(t, 6, repos.templateDeletes.Load())
	require.EqualValues(t, 6, sets.creates.Load())
	require.EqualValues(t, 12, sets.previews.Load())
	require.EqualValues(t, 6, sets.deletes.Load())
	require.EqualValues(t, 12, sets.watches.Load())
	require.EqualValues(t, 12, apps.rollbacks.Load())
	require.EqualValues(t, 12, apps.deletions.Load())
	require.EqualValues(t, 12, apps.reconnects.Load())
	require.EqualValues(t, 6, apps.refreshes.Load())
	require.EqualValues(t, 30, apps.editSpecs.Load())
	require.EqualValues(t, 6, apps.approved.Load())
	require.EqualValues(t, 6, apps.patches.Load())
	require.EqualValues(t, 6, apps.stops.Load())
	require.EqualValues(t, 18, apps.actionAttempts.Load())
	require.EqualValues(t, 6, apps.oldActions.Load())
	require.EqualValues(t, 6, apps.resourceUpdates.Load())
	require.EqualValues(t, 12, apps.resourceDeletes.Load())
	require.EqualValues(t, 6, keys.added.Load())
	require.EqualValues(t, 6, keys.removed.Load())
	require.EqualValues(t, 7, projects.calls.Load())
	require.EqualValues(t, 6, projects.updates.Load())
	require.EqualValues(t, 60, projects.ruleUpdates.Load())
	require.EqualValues(t, 30, projects.integrityUpdates.Load())
	require.EqualValues(t, 42, projects.windowUpdates.Load())
	require.EqualValues(t, 36, projects.roleUpdates.Load())
	require.EqualValues(t, 6, projects.createdTokens.Load())
	require.EqualValues(t, 6, projects.deletedTokens.Load())
	require.EqualValues(t, 6, projects.deletes.Load())
}
