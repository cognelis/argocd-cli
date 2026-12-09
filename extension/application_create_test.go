package commands

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	appapi "github.com/argoproj/argo-cd/v3/pkg/apiclient/application"
	appv1 "github.com/argoproj/argo-cd/v3/pkg/apis/application/v1alpha1"
	"github.com/stretchr/testify/require"
)

func (s *productApps) Create(_ context.Context, q *appapi.ApplicationCreateRequest) (*appv1.Application, error) {
	app := q.Application
	require.Equal(s.t, "ns", app.Namespace)
	require.True(s.t, q.GetValidate())
	switch app.Name {
	case "manifest-flags":
		require.True(s.t, q.GetUpsert())
		require.Equal(s.t, "ops", app.Spec.Project)
		require.Equal(s.t, "delivery", app.Spec.Destination.Namespace)
		require.Equal(s.t, "small", app.Labels["tier"])
		require.Equal(s.t, "a=b", app.Annotations["note"])
		require.Contains(s.t, app.Finalizers, "resources-finalizer.argocd.argoproj.io")
		require.NotNil(s.t, app.Spec.Source.Helm)
		require.JSONEq(s.t, `{"build":9007199254740993}`, string(app.Spec.Source.Helm.ValuesObject.Raw))
		require.Equal(s.t, `a\,b`, app.Spec.Source.Helm.Parameters[0].Value)
		require.True(s.t, *app.Spec.SyncPolicy.Automated.SelfHeal)
		require.Equal(s.t, []string{"CreateNamespace=true"}, []string(app.Spec.SyncPolicy.SyncOptions))
		require.EqualValues(s.t, 3, app.Spec.SyncPolicy.Retry.Limit)
		require.Equal(s.t, "5s", app.Spec.SyncPolicy.Retry.Backoff.Duration)
	case "manifest-first", "manifest-second":
		require.False(s.t, q.GetUpsert())
		require.Len(s.t, app.Spec.Sources, 2)
		require.Equal(s.t, "base", app.Spec.Sources[0].Name)
		require.Equal(s.t, "overrides", app.Spec.Sources[1].Name)
	default:
		s.t.Errorf("unexpected application %q", app.Name)
	}
	return app, nil
}

func productTestAppCreate(t *testing.T, check, fail func(...string) string) {
	t.Helper()
	tmp := t.TempDir()
	values := filepath.Join(tmp, "values.yaml")
	require.NoError(t, os.WriteFile(values, []byte("build: 9007199254740993\n"), 0600))
	require.Contains(t, check("app", "create", "ns/manifest-flags", "--repo", "https://repo.invalid", "--path", "chart", "--project", "ops", "--dest-namespace", "delivery", "-l", "tier=small", "--annotations", "note=a=b", "--set-finalizer", "--upsert", "--values-literal-file", values, "--helm-set", "peers=a,b", "--sync-policy", "automated", "--self-heal", "--sync-option", "CreateNamespace=true", "--sync-retry-limit", "3"), "manifest-flags' created")
	manifest := filepath.Join(tmp, "apps.yaml")
	input := ""
	for _, name := range []string{"manifest-first", "manifest-second"} {
		input += "---\nmetadata:\n  name: " + name + "\nspec:\n  sources:\n    - {name: base, path: one}\n    - {name: overrides, ref: two}\n"
	}
	require.NoError(t, os.WriteFile(manifest, []byte(input), 0600))
	out := check("app", "create", "-f", manifest, "-N", "ns")
	require.Contains(t, out, "manifest-first' created")
	require.Contains(t, out, "manifest-second' created")
	require.Contains(t, fail("app", "create", "wrong", "-f", manifest, "-N", "ns"), "differs")
}
