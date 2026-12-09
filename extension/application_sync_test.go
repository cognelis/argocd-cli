package commands

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	appapi "github.com/argoproj/argo-cd/v3/pkg/apiclient/application"
	appv1 "github.com/argoproj/argo-cd/v3/pkg/apis/application/v1alpha1"
	repoapi "github.com/argoproj/argo-cd/v3/reposerver/apiclient"
	"github.com/stretchr/testify/require"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func productSyncFixture(name string) *appv1.Application {
	return &appv1.Application{ObjectMeta: meta.ObjectMeta{Name: name, Namespace: "ns", ResourceVersion: "64"}, Spec: appv1.ApplicationSpec{Project: "ops", Sources: appv1.ApplicationSources{{Name: "base", Path: "one"}, {Name: "overlay", Path: "two"}}, Destination: appv1.ApplicationDestination{Name: "work", Namespace: "delivery"}}, Status: appv1.ApplicationStatus{Resources: []appv1.ResourceStatus{{Group: "apps", Kind: "Deployment", Name: name, Namespace: "delivery"}, {Kind: "Service", Name: "other", Namespace: "delivery"}}}}
}
func productSyncResources(name string) *appapi.ManagedResourcesResponse {
	live := fmt.Sprintf(`{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"%s","namespace":"delivery","labels":{"scope":"selected"}},"spec":{"replicas":1}}`, name)
	target := strings.Replace(live, `"replicas":1`, `"replicas":2`, 1)
	if name == "sync-same" {
		target = live
	}
	return &appapi.ManagedResourcesResponse{Items: []*appv1.ResourceDiff{{Group: "apps", Kind: "Deployment", Name: name, Namespace: "delivery", LiveState: live, TargetState: target, NormalizedLiveState: live, PredictedLiveState: target, Modified: live != target}, {Kind: "Secret", Name: "hidden", LiveState: `{"apiVersion":"v1","kind":"Secret","data":{"redacted":"fixture" }}`, TargetState: "null"}}}
}

func (s *productApps) Sync(_ context.Context, q *appapi.ApplicationSyncRequest) (*appv1.Application, error) {
	name := q.GetName()
	require.True(s.t, strings.HasPrefix(name, "sync-"))
	require.Equal(s.t, "ns", q.GetAppNamespace())
	switch name {
	case "sync-alpha", "sync-beta":
		require.Len(s.t, q.Resources, 1)
		require.Equal(s.t, name, q.Resources[0].Name)
		require.Equal(s.t, "delivery", q.Resources[0].Namespace)
		require.True(s.t, q.GetDryRun())
		require.True(s.t, q.Strategy.Apply.Force)
		require.EqualValues(s.t, 2, q.RetryStrategy.Limit)
		require.Equal(s.t, []string{"Replace=true", "ServerSideApply=true", "ApplyOutOfSyncOnly=true"}, q.SyncOptions.Items)
	case "sync-reviewed":
		require.Equal(s.t, []string{"sha"}, q.Revisions)
		require.Equal(s.t, []int64{2}, q.SourcePositions)
		require.Equal(s.t, "operator", q.Infos[0].Name)
		require.Equal(s.t, "fixture", q.Infos[0].Value)
		require.True(s.t, q.GetPrune())
	}
	s.syncs.Add(1)
	return productSyncFixture(name), nil
}

func (s *productApps) ServerSideDiff(ctx context.Context, q *appapi.ApplicationServerSideDiffQuery) (*appapi.ApplicationServerSideDiffResponse, error) {
	require.Equal(s.t, "ns", q.GetAppNamespace())
	require.Equal(s.t, "ops", q.GetProject())
	require.Len(s.t, q.LiveResources, len(q.TargetManifests))
	modified := false
	res := appapi.ApplicationServerSideDiffResponse{Modified: &modified}
	for i, r := range q.LiveResources {
		require.NotEqual(s.t, "Secret", r.Kind)
		res.Items = append(res.Items, &appv1.ResourceDiff{LiveState: r.LiveState, TargetState: q.TargetManifests[i], Modified: r.LiveState != q.TargetManifests[i]})
		modified = modified || res.Items[i].Modified
	}
	return &res, nil
}
func (s *productApps) GetManifestsWithFiles(stream appapi.ApplicationService_GetManifestsWithFilesServer) error {
	header, err := stream.Recv()
	if err != nil {
		return err
	}
	q := header.GetQuery()
	require.NotNil(s.t, q)
	require.Equal(s.t, "sync-alpha", q.GetName())
	require.Equal(s.t, "ns", q.GetAppNamespace())
	var data bytes.Buffer
	for {
		frame, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		require.NotNil(s.t, frame.GetChunk())
		data.Write(frame.GetChunk().Chunk)
	}
	hash := sha256.Sum256(data.Bytes())
	require.Equal(s.t, hex.EncodeToString(hash[:]), q.GetChecksum())
	gz, err := gzip.NewReader(&data)
	require.NoError(s.t, err)
	defer gz.Close()
	tr := tar.NewReader(gz)
	h, err := tr.Next()
	require.NoError(s.t, err)
	require.Equal(s.t, "sub/chosen.yaml", h.Name)
	b, err := io.ReadAll(tr)
	require.NoError(s.t, err)
	require.Equal(s.t, "selected", string(b))
	_, err = tr.Next()
	require.ErrorIs(s.t, err, io.EOF)
	s.uploads.Add(1)
	return stream.SendAndClose(&repoapi.ManifestResponse{Manifests: []string{productSyncResources("sync-alpha").Items[0].TargetState}})
}
func productTestSyncAndDiff(t *testing.T, bin, ingress string, s *productApps, check, fail func(...string) string) {
	t.Helper()
	run := check
	check = func(args ...string) string {
		t.Helper()
		t.Logf("%s %s: %s", filepath.Base(bin), ingress, strings.Join(args, " "))
		return run(args...)
	}
	start := s.syncs.Load()
	out := check("app", "diff", "ns/sync-alpha", "--exit-code=false")
	require.Contains(t, out, "replicas")
	require.NotContains(t, out, "hidden")
	require.Empty(t, check("app", "diff", "ns/sync-same"))
	serverDiff := []string{"app", "diff", "ns/sync-alpha", "--server-side-diff", "--exit-code=false"}
	if ingress == "REST" {
		require.Contains(t, fail(serverDiff...), "unavailable over RPC")
	} else {
		require.Contains(t, check(serverDiff...), "replicas")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "--profile", "b", "app", "diff", "ns/sync-alpha", "--diff-exit-code", "17")
	data, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	require.ErrorAs(t, err, &exit)
	require.Equal(t, 17, exit.ExitCode())
	require.NotContains(t, string(data), "command_failed")
	require.Empty(t, check("app", "sync", "-N", "ns", "-l", "pipeline=sync", "--project", "ops", "--label", "scope=selected", "--resource", "!:Service:*", "--async", "--dry-run", "--strategy", "apply", "--force", "--replace", "--server-side", "--apply-out-of-sync-only", "--retry-limit", "2"))
	require.Equal(t, start+2, s.syncs.Load())
	require.Contains(t, check("app", "sync", "ns/sync-same", "--preview-changes", "--async"), "No Differences")
	require.Equal(t, start+2, s.syncs.Load())
	require.Contains(t, fail("app", "sync", "ns/sync-alpha", "--async", "--resource", "apps:Deployment:missing"), "no matching")
	require.Contains(t, check("app", "sync", "ns/sync-reviewed", "--preview-changes", "--assumeYes", "--async", "--prune", "--info", "operator=fixture", "--revisions", "sha", "--source-names", "overlay"), "replicas")
	require.Equal(t, start+3, s.syncs.Load())
	require.Contains(t, check("app", "sync", "ns/sync-blocking", "--timeout", "5", "-o", "json"), "new operation completed")
	require.Equal(t, start+4, s.syncs.Load())
	dir := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(dir, "sub"), 0700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "sub/chosen.yaml"), []byte("selected"), 0600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "unselected.json"), []byte("unused"), 0600))
	opts := []string{"app", "diff", "ns/sync-alpha", "--exit-code=false", "--local", dir, "--server-side-generate", "--local-include", "chosen.yaml"}
	count := s.uploads.Load()
	if ingress == "REST" {
		require.Contains(t, fail(opts...), "requires a gRPC or gRPC-Web endpoint")
		require.Equal(t, count, s.uploads.Load())
	} else {
		require.Contains(t, check(opts...), "replicas")
		require.Equal(t, count+1, s.uploads.Load())
	}
}
