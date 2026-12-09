package commands

import (
	"context"
	"slices"
	"testing"

	projectapi "github.com/argoproj/argo-cd/v3/pkg/apiclient/project"
	appv1 "github.com/argoproj/argo-cd/v3/pkg/apis/application/v1alpha1"
	"github.com/stretchr/testify/require"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func productWindowProject() *appv1.AppProject {
	return &appv1.AppProject{ObjectMeta: meta.ObjectMeta{Name: "windows", ResourceVersion: "81"}, Spec: appv1.AppProjectSpec{SyncWindows: appv1.SyncWindows{&appv1.SyncWindow{Kind: "deny", Schedule: "0 20 * * *", Duration: "1h", TimeZone: "Asia/Singapore", Applications: []string{"api-*"}, Description: "maintenance"}}}}
}
func (s *productProjects) GetSyncWindowsState(_ context.Context, q *projectapi.SyncWindowsQuery) (*projectapi.SyncWindowsResponse, error) {
	require.Equal(s.t, "windows", q.Name)
	return &projectapi.SyncWindowsResponse{Windows: productWindowProject().Spec.SyncWindows}, nil
}
func (s *productProjects) checkWindowUpdate(p *appv1.AppProject) {
	require.Equal(s.t, "81", p.ResourceVersion)
	windows := p.Spec.SyncWindows
	switch len(windows) {
	case 2:
		w := windows[1]
		require.Equal(s.t, "allow", w.Kind)
		require.Equal(s.t, "UTC", w.TimeZone)
		require.True(s.t, w.UseAndOperator)
		require.Equal(s.t, []string{"ns", "another"}, w.Namespaces)
	case 1:
		w := windows[0]
		require.Equal(s.t, "Asia/Singapore", w.TimeZone)
		require.Contains(s.t, []string{"maintenance", "hotfix"}, w.Description)
		require.Equal(s.t, []string{"api-*"}, w.Applications)
	case 0:
	default:
		s.t.Error("unexpected sync window mutation")
	}
	s.windowUpdates.Add(1)
}
func productTestWindows(t *testing.T, check, fail func(...string) string) {
	t.Helper()
	run := func(args ...string) string { return check(slices.Concat([]string{"proj", "windows"}, args)...) }
	require.Contains(t, run("list", "windows"), "Active")
	require.Contains(t, run("list", "windows", "-o", "yaml"), "maintenance")
	require.Empty(t, run("add", "windows", "-k", "allow", "--schedule", "0 3 * * *", "--duration", "1h", "--namespaces", "ns,another", "--use-and-operator"))
	require.Empty(t, run("update", "windows", "0", "--description", "hotfix"))
	for _, action := range []string{"enable-manual-sync", "disable-manual-sync", "enable-sync-overrun", "disable-sync-overrun", "delete"} {
		require.Empty(t, run(action, "windows", "0"))
	}
	require.Contains(t, fail("proj", "windows", "update", "windows", "12", "--description", "ignore"), "not found")
}
