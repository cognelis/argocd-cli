package commands

import (
	"context"
	"encoding/json"
	"testing"

	appapi "github.com/argoproj/argo-cd/v3/pkg/apiclient/application"
	settingsapi "github.com/argoproj/argo-cd/v3/pkg/apiclient/settings"
	appv1 "github.com/argoproj/argo-cd/v3/pkg/apis/application/v1alpha1"
	"github.com/stretchr/testify/require"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
)

type productReadSettings struct {
	settingsapi.UnimplementedSettingsServiceServer
}

func (*productReadSettings) Get(context.Context, *settingsapi.SettingsQuery) (*settingsapi.Settings, error) {
	return &settingsapi.Settings{URL: "https://fixture.invalid/argo"}, nil
}

func (s *productApps) GetApplicationSyncWindows(_ context.Context, q *appapi.ApplicationSyncWindowsQuery) (*appapi.ApplicationSyncWindowsResponse, error) {
	require.Equal(s.t, "ns", q.GetAppNamespace())
	require.Equal(s.t, "read-app", q.GetName())
	windows := []*appapi.ApplicationSyncWindow{{Kind: new("deny"), Schedule: new("* * * * *"), Duration: new("1h"), ManualSync: new(true)}}
	return &appapi.ApplicationSyncWindowsResponse{AssignedWindows: windows, ActiveWindows: windows, CanSync: new(true)}, nil
}

func productReadApp() *appv1.Application {
	return &appv1.Application{ObjectMeta: meta.ObjectMeta{Name: "read-app", Namespace: "ns", ResourceVersion: "912"},
		Spec: appv1.ApplicationSpec{Project: "ops", Sources: appv1.ApplicationSources{{Name: "values", Ref: "values"}, {Name: "chart", TargetRevision: "main", Helm: &appv1.ApplicationSourceHelm{Parameters: []appv1.HelmParameter{{Name: "replicas", Value: "3"}}}}}},
		Status: appv1.ApplicationStatus{Sync: appv1.SyncStatus{Status: "Synced"}, Health: appv1.AppHealthStatus{Status: "Healthy"}, OperationState: &appv1.OperationState{Phase: "Succeeded", Message: "fixture sync completed"},
			Resources: []appv1.ResourceStatus{{Group: "apps", Kind: "Deployment", Namespace: "ns", Name: "main", Status: "Synced"}}}}
}
func productReadTree() *appv1.ApplicationTree {
	root := appv1.ResourceRef{Group: "apps", Version: "v1", Kind: "Deployment", Name: "main", Namespace: "ns", UID: "root"}
	return &appv1.ApplicationTree{Nodes: []appv1.ResourceNode{{ResourceRef: root}, {ResourceRef: appv1.ResourceRef{Kind: "Pod", Name: "child"}, ParentRefs: []appv1.ResourceRef{root}, Health: &appv1.HealthStatus{Status: "Progressing", Message: "starting"}}}, OrphanedNodes: []appv1.ResourceNode{{ResourceRef: appv1.ResourceRef{Kind: "Service", Name: "unowned"}}}}
}

func productTestAppReads(t *testing.T, check func(...string) string) {
	productTestManifests(t, check)
	var app appv1.Application
	require.NoError(t, json.Unmarshal([]byte(check("app", "get", "ns/read-app", "--hard-refresh", "-o", "json")), &app))
	require.Equal(t, "912", app.ResourceVersion)
	result := check("app", "get", "read-app", "-N", "ns", "--show-operation", "--show-params", "--source-name", "chart", "-o", "tree=detailed")
	for _, field := range []string{"https://fixture.invalid/argo/applications/read-app", "replicas", "fixture sync completed", "Manual Allowed", "Deployment/main", "└─Pod/child", "starting"} {
		require.Contains(t, result, field)
	}
	result = check("app", "resources", "ns/read-app", "--project", "ops", "--output", "tree=detailed")
	for _, field := range []string{"main", "child", "unowned", "starting"} {
		require.Contains(t, result, field)
	}
	require.NotContains(t, check("app", "resources", "ns/read-app", "--orphaned"), "child")
	require.NotContains(t, check("app", "resources", "ns/read-app", "--orphaned=false"), "unowned")
}
