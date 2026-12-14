package commands

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	appapi "github.com/argoproj/argo-cd/v3/pkg/apiclient/application"
	appv1 "github.com/argoproj/argo-cd/v3/pkg/apis/application/v1alpha1"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func (s *productApps) lifecycleApp(q *appapi.ApplicationQuery) *appv1.Application {
	app := productReadApp()
	app.Name = q.GetName()
	app.ResourceVersion = "140"
	when := meta.NewTime(time.Unix(5000, 0).UTC())
	app.Status.OperationState.FinishedAt = &when
	app.Status.ReconciledAt = &when
	app.Status.History = appv1.RevisionHistories{{ID: 9007199254740993}, {ID: 29}}
	switch app.Name {
	case "life-reconnect":
		if q.GetRefresh() == "normal" {
			s.refreshes.Add(1)
			app.ResourceVersion = "143"
			return app
		}
		if s.reconnects.Load()%2 == 1 {
			app.ResourceVersion = "141"
		}
		app.Operation = &appv1.Operation{Sync: &appv1.SyncOperation{}}
	case "life-selected":
		app.Status.Sync.Status = "OutOfSync"
		app.Status.Resources = append(app.Status.Resources, appv1.ResourceStatus{Kind: "Pod", Namespace: "ns", Name: "ignored", Status: "OutOfSync"})
	case "life-timeout":
		app.Status.Health.Status = "Suspended"
	}
	return app
}
func (s *productApps) Rollback(_ context.Context, q *appapi.ApplicationRollbackRequest) (*appv1.Application, error) {
	require.Equal(s.t, "life-rollback", q.GetName())
	require.Equal(s.t, "ns", q.GetAppNamespace())
	if q.GetPrune() {
		require.EqualValues(s.t, 29, q.GetId())
	} else {
		require.EqualValues(s.t, 9007199254740993, q.GetId())
	}
	s.rollbacks.Add(1)
	return productReadApp(), nil
}
func (s *productApps) Delete(_ context.Context, q *appapi.ApplicationDeleteRequest) (*appapi.ApplicationResponse, error) {
	require.Equal(s.t, "ns", q.GetAppNamespace())
	switch q.GetName() {
	case "life-delete-selector":
		require.Nil(s.t, q.Cascade)
		require.Nil(s.t, q.PropagationPolicy)
	case "life-delete":
		require.NotNil(s.t, q.Cascade)
		require.False(s.t, q.GetCascade())
		require.Equal(s.t, "background", q.GetPropagationPolicy())
	default:
		s.t.Errorf("unexpected delete target %q", q.GetName())
		return nil, status.Error(codes.InvalidArgument, "unexpected target")
	}
	s.deletions.Add(1)
	return &appapi.ApplicationResponse{}, nil
}
func (s *productApps) Watch(q *appapi.ApplicationQuery, stream appapi.ApplicationService_WatchServer) error {
	require.Equal(s.t, "ns", q.GetAppNamespace())
	a := productReadApp()
	a.Name = q.GetName()
	e := &appv1.ApplicationWatchEvent{Type: "DELETED", Application: *a}
	switch q.GetName() {
	case "sync-blocking":
		require.Equal(s.t, "140", q.GetResourceVersion())
		e.Type = "MODIFIED"
		stamp := meta.NewTime(time.Unix(8000, 0).UTC())
		e.Application.Status.ReconciledAt = &stamp
		e.Application.Status.OperationState.FinishedAt = &stamp
		e.Application.Status.OperationState.Message = "new operation completed"
	case "life-reconnect":
		if s.reconnects.Add(1)%2 == 1 {
			require.Equal(s.t, "140", q.GetResourceVersion())
			return status.Error(codes.Unavailable, "retry")
		}
		require.Equal(s.t, "141", q.GetResourceVersion())
		reconciled := meta.NewTime(time.Unix(5200, 0).UTC())
		e.Type = "MODIFIED"
		e.Application.Status.OperationState.FinishedAt = &reconciled
		if err := stream.Send(e); err != nil {
			return err
		}
		e.Application.Status.ReconciledAt = &reconciled
	case "life-delete", "life-await-delete":
		require.Equal(s.t, "140", q.GetResourceVersion())
	case "life-timeout":
		<-stream.Context().Done()
		return stream.Context().Err()
	default:
		return status.Error(codes.FailedPrecondition, "unexpected watch")
	}
	return stream.Send(e)
}
func productTestAppLifecycle(t *testing.T, check, fail func(...string) string) {
	var a appv1.Application
	require.NoError(t, json.Unmarshal([]byte(check("app", "wait", "ns/life-reconnect", "--timeout", "8", "-o", "json")), &a))
	require.Equal(t, "143", a.ResourceVersion)
	require.NoError(t, json.Unmarshal([]byte(check("app", "wait", "ns/life-selected", "--sync", "--resource", "*:*:*", "--resource", "!*:Pod:ns/*", "--timeout", "2", "-o", "json")), &a))
	require.Contains(t, check("app", "wait", "-N", "ns", "life-await-delete", "--delete", "--timeout", "2"), "deleted")
	require.Contains(t, fail("app", "wait", "ns/life-timeout", "--health", "--timeout", "1", "-o", "json"), "timed out")
	require.Contains(t, fail("app", "wait", "ns/life-timeout", "--sync", "--resource", "apps:Deployment:ns/absent", "--timeout", "1", "-o", "json"), "timed out")
	require.Contains(t, fail("app", "wait", "ns/life-selected", "--resource", "bad"), "GROUP:KIND")
	require.Contains(t, fail("app", "rollback", "ns/life-rollback", "7"), "in history")
	require.Contains(t, check("app", "rollback", "ns/life-rollback", "--timeout", "2", "-o", "json"), "9007199254740993")
	require.Contains(t, check("app", "rollback", "ns/life-rollback", "29", "--prune", "--timeout", "2", "-o", "yaml"), "life-rollback")
	require.Contains(t, check("app", "delete", "ns/life-delete", "--yes", "--cascade=false", "-p", "background", "--wait"), "deleted")
	require.Contains(t, check("app", "delete", "unused", "-N", "ns", "-l", "for=deletion", "--yes"), "ns/life-delete-selector")
}
