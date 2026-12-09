package commands

import (
	"context"
	appapi "github.com/argoproj/argo-cd/v3/pkg/apiclient/application"
	repoapi "github.com/argoproj/argo-cd/v3/reposerver/apiclient"
	"github.com/stretchr/testify/require"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func (s *productApps) GetManifests(_ context.Context, q *appapi.ApplicationManifestQuery) (*repoapi.ManifestResponse, error) {
	require.Equal(s.t, "ns", q.GetAppNamespace())
	if strings.HasPrefix(q.GetName(), "sync-") {
		data := productSyncResources(q.GetName()).Items[0].TargetState
		return &repoapi.ManifestResponse{Manifests: []string{data}}, nil
	}
	require.Equal(s.t, "read-app", q.GetName())
	require.Equal(s.t, []string{"test-revision"}, q.Revisions)
	require.Equal(s.t, []int64{2}, q.SourcePositions)
	return &repoapi.ManifestResponse{Manifests: []string{workloadFixture}}, nil
}
func productTestManifests(t *testing.T, check func(...string) string) {
	t.Helper()
	require.Contains(t, check("app", "manifests", "ns/read-app", "--source", "live"), "name: worker")
	require.Contains(t, check("app", "manifests", "ns/read-app"), "name: updated-worker")
	require.Contains(t, check("app", "manifests", "ns/read-app", "--revisions", "test-revision", "--source-names", "chart"), "name: worker")
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "manifest.yaml"), []byte("apiVersion: v1\nkind: ConfigMap\nmetadata: {name: local-result}\n---\napiVersion: v1\nkind: Secret\nmetadata: {name: filtered}\n"), 0600))
	out := check("app", "manifests", "ns/local-app", "--local", dir)
	require.Contains(t, out, "name: local-result")
	require.NotContains(t, out, "filtered")
}
