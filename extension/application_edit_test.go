package commands

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	appapi "github.com/argoproj/argo-cd/v3/pkg/apiclient/application"
	appv1 "github.com/argoproj/argo-cd/v3/pkg/apis/application/v1alpha1"
	"github.com/stretchr/testify/require"
)

func (s *productApps) UpdateSpec(_ context.Context, q *appapi.ApplicationUpdateSpecRequest) (*appv1.ApplicationSpec, error) {
	require.Equal(s.t, "read-app", q.GetName())
	require.Equal(s.t, "ns", q.GetAppNamespace())
	if len(q.Spec.Sources) == 3 {
		require.True(s.t, q.GetValidate())
		require.Equal(s.t, "values", q.Spec.Sources[0].Name)
		require.Equal(s.t, "replicas", q.Spec.Sources[1].Helm.Parameters[0].Name)
		require.Equal(s.t, "added", q.Spec.Sources[2].Name)
		require.Equal(s.t, "new", q.Spec.Sources[2].Helm.Parameters[0].Name)
	} else if q.Spec.Project == "ops" && len(q.Spec.Sources) == 2 {
		require.False(s.t, q.GetValidate())
		require.Equal(s.t, "values", q.Spec.Sources[0].Ref)
		if len(q.Spec.Sources[1].Helm.Parameters) > 0 {
			require.Equal(s.t, "renovate", q.Spec.Sources[1].TargetRevision)
			require.Equal(s.t, "8", q.Spec.Sources[1].Helm.Parameters[0].Value)
			require.True(s.t, q.Spec.Sources[1].Helm.Parameters[0].ForceString)
		}
	} else if q.Validate == nil {
		require.Len(s.t, q.Spec.Sources, 1)
		require.Equal(s.t, "values", q.Spec.Sources[0].Name)
	} else {
		require.False(s.t, *q.Validate)
		require.Equal(s.t, "edited", q.Spec.Project)
	}
	s.editSpecs.Add(1)
	return q.Spec, nil
}
func (s *productApps) Update(_ context.Context, q *appapi.ApplicationUpdateRequest) (*appv1.Application, error) {
	require.Equal(s.t, "read-app", q.Application.Name)
	require.Equal(s.t, "ns", q.Application.Namespace)
	require.Equal(s.t, "912", q.Application.ResourceVersion)
	require.Equal(s.t, "ops", q.GetProject())
	require.False(s.t, q.GetValidate())
	_, err := time.Parse(time.RFC3339, q.Application.Annotations["argocd.argoproj.io/deletion-approved"])
	require.NoError(s.t, err)
	s.approved.Add(1)
	return q.Application, nil
}
func productTestEdits(t *testing.T, check, fail func(...string) string) {
	t.Helper()
	editor := filepath.Join(t.TempDir(), "edit-spec")
	require.NoError(t, os.WriteFile(editor, []byte("#!/bin/sh\n"+`if grep -q '^project:' "$1"; then
printf '%s\n' 'project: edited' > "$1"
else
printf '%s\n' 'description: edited' > "$1"
fi
`), 0700))
	t.Setenv("EDITOR", editor)
	require.Empty(t, check("app", "edit", "ns/read-app"))
	require.Empty(t, check("proj", "edit", "edit-proj"))
	require.Empty(t, check("app", "unset", "ns/read-app", "--source-name", "chart", "-p", "replicas"))
	require.Empty(t, check("app", "unset", "ns/read-app", "--source-name", "chart", "-p", "missing"))
	require.Contains(t, fail("app", "set", "ns/read-app", "--revision", "test"), "valid source")
	require.Empty(t, check("app", "set", "ns/read-app", "--source-position", "2", "--revision", "renovate", "--helm-set-string", "replicas=8", "--validate=false"))
	require.Contains(t, check("app", "add-source", "ns/read-app", "--repo", "https://repo.invalid", "--path", "chart", "--source-name", "added", "-p", "new=2"), "updated successfully")
	productTestAppCreate(t, check, fail)
	require.Contains(t, check("app", "remove-source", "ns/read-app", "--source-name", "chart"), "updated successfully")
	require.Contains(t, fail("app", "remove-source", "ns/read-app", "--source-position", "0"), "valid source")
	require.Contains(t, check("app", "confirm-deletion", "ns/read-app"), "updated successfully")
}
