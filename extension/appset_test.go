package commands

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	setapi "github.com/argoproj/argo-cd/v3/pkg/apiclient/applicationset"
	appv1 "github.com/argoproj/argo-cd/v3/pkg/apis/application/v1alpha1"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
)

type productSets struct {
	setapi.UnimplementedApplicationSetServiceServer
	t                                   *testing.T
	creates, previews, deletes, watches atomic.Int32
}

func (s *productSets) Get(_ context.Context, q *setapi.ApplicationSetGetQuery) (*appv1.ApplicationSet, error) {
	require.Equal(s.t, "ns", q.AppsetNamespace)
	if q.Name == "new-set" {
		return nil, status.Error(codes.NotFound, "absent")
	}
	require.Contains(s.t, []string{"set", "delete-set"}, q.Name)
	return &appv1.ApplicationSet{ObjectMeta: meta.ObjectMeta{Name: q.Name, Namespace: "ns", ResourceVersion: "410"}}, nil
}

func (s *productSets) List(_ context.Context, q *setapi.ApplicationSetListQuery) (*appv1.ApplicationSetList, error) {
	require.Equal(s.t, "ns", q.AppsetNamespace)
	require.Equal(s.t, []string{"demo", "ops"}, q.Projects)
	require.Equal(s.t, "env=test", q.Selector)
	return &appv1.ApplicationSetList{Items: []appv1.ApplicationSet{{ObjectMeta: meta.ObjectMeta{Name: "set", Namespace: "ns"}}}}, nil
}

func (s *productSets) checkSet(obj *appv1.ApplicationSet) {
	require.Equal(s.t, "ns", obj.Namespace)
	require.True(s.t, obj.Spec.SyncPolicy.PreserveResourcesOnDeletion)
	require.Len(s.t, obj.Spec.Generators, 1)
	require.JSONEq(s.t, `{"cluster":"east","generation":9007199254740993}`, string(obj.Spec.Generators[0].List.Elements[0].Raw))
	require.Contains(s.t, string(obj.Spec.Generators[0].List.Elements[0].Raw), "9007199254740993")
}

func (s *productSets) Generate(_ context.Context, q *setapi.ApplicationSetGenerateRequest) (*setapi.ApplicationSetGenerateResponse, error) {
	s.checkSet(q.ApplicationSet)
	return &setapi.ApplicationSetGenerateResponse{Applications: []*appv1.Application{{ObjectMeta: meta.ObjectMeta{Namespace: "ns", Name: "generated"}}}}, nil
}
func (s *productSets) Create(_ context.Context, q *setapi.ApplicationSetCreateRequest) (*appv1.ApplicationSet, error) {
	s.checkSet(q.Applicationset)
	require.True(s.t, q.Upsert)
	if q.DryRun {
		s.previews.Add(1)
	} else {
		s.creates.Add(1)
	}
	return q.Applicationset, nil
}
func (s *productSets) Delete(_ context.Context, q *setapi.ApplicationSetDeleteRequest) (*setapi.ApplicationSetResponse, error) {
	require.Equal(s.t, "ns", q.AppsetNamespace)
	require.Equal(s.t, "delete-set", q.Name)
	s.deletes.Add(1)
	return &setapi.ApplicationSetResponse{}, nil
}
func (s *productSets) Watch(q *setapi.ApplicationSetWatchQuery, stream setapi.ApplicationSetService_WatchServer) error {
	require.Equal(s.t, "ns", q.AppSetNamespace)
	require.Equal(s.t, "410", q.ResourceVersion)
	app := appv1.ApplicationSet{ObjectMeta: meta.ObjectMeta{Name: q.Name, Namespace: "ns"}}
	event := appv1.ApplicationSetWatchEvent{Type: "DELETED", ApplicationSet: app}
	if q.Name == "set" {
		event.Type = "MODIFIED"
		event.ApplicationSet.Status.Conditions = []appv1.ApplicationSetCondition{{Type: "ResourcesUpToDate", Status: "True"}}
	}
	s.watches.Add(1)
	return stream.Send(&event)
}
func productTestAppSets(t *testing.T, check func(...string) string) {
	dir := t.TempDir()
	file := filepath.Join(dir, "set.yaml")
	manifest := "apiVersion: argoproj.io/v1alpha1\nkind: ApplicationSet\nmetadata:\n  name: set\nspec:\n  syncPolicy:\n    preserveResourcesOnDeletion: true\n  generators:\n  - list:\n      elements:\n      - cluster: east\n        generation: 9007199254740993\n"
	require.NoError(t, os.WriteFile(file, []byte(manifest), 0600))
	require.Equal(t, "ns/set\n", check("appset", "list", "-N", "ns", "-p", "demo", "-p", "ops", "-l", "env=test", "-o", "name"))
	require.Contains(t, check("appset", "get", "ns/set", "-N", "ignored", "-o", "json"), "410")
	require.Contains(t, check("appset", "generate", file, "-N", "ns", "-o", "json"), `"kind": "Application"`)
	require.Contains(t, check("appset", "create", file, "--upsert", "--wait", "-N", "ns", "-o", "json"), "resources are up to date")
	require.NoError(t, os.WriteFile(file, []byte(manifest+"---\n"+strings.Replace(manifest, "name: set", "name: new-set", 1)), 0600))
	output := check("appset", "create", file, "--upsert", "--dry-run", "--wait", "-N", "ns", "-o", "json")
	require.Equal(t, 2, strings.Count(output, "(dry-run)"))
	require.Contains(t, output, "'new-set' created")
	require.Contains(t, check("appset", "delete", "ns/delete-set", "--wait", "--yes"), "deleted")
}
