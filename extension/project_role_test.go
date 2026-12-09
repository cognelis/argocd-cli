package commands

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"slices"
	"strings"
	"testing"

	projectapi "github.com/argoproj/argo-cd/v3/pkg/apiclient/project"
	appv1 "github.com/argoproj/argo-cd/v3/pkg/apis/application/v1alpha1"
	"github.com/stretchr/testify/require"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const existingRolePolicy = "p, proj:roles:reader, logs, get, roles/*, allow"

func productRoleProject() *appv1.AppProject {
	tokens := []appv1.JWTToken{{ID: "current", IssuedAt: 9007199254740993}}
	return &appv1.AppProject{ObjectMeta: meta.ObjectMeta{Name: "roles", ResourceVersion: "72"}, Spec: appv1.AppProjectSpec{Roles: []appv1.ProjectRole{{Name: "reader", Description: "fixture role", Groups: []string{"engineering"}, Policies: []string{existingRolePolicy}}}}, Status: appv1.AppProjectStatus{JWTTokensByRole: map[string]appv1.JWTTokens{"reader": {Items: tokens}}}}
}
func (s *productProjects) checkRoleUpdate(p *appv1.AppProject) {
	require.Equal(s.t, "72", p.ResourceVersion)
	require.EqualValues(s.t, 9007199254740993, p.Status.JWTTokensByRole["reader"].Items[0].IssuedAt)
	switch len(p.Spec.Roles) {
	case 0:
	case 2:
		require.Equal(s.t, "new", p.Spec.Roles[1].Name)
		require.Equal(s.t, "developers", p.Spec.Roles[1].Description)
	case 1:
		r := p.Spec.Roles[0]
		require.Equal(s.t, "reader", r.Name)
		switch {
		case len(r.Groups) == 2:
			require.Equal(s.t, "new-group", r.Groups[1])
		case len(r.Policies) == 2:
			require.Equal(s.t, "p, proj:roles:reader, applications, sync, roles/demo, deny", r.Policies[1])
		default:
			require.True(s.t, len(r.Groups) == 0 || len(r.Policies) == 0)
		}
	default:
		s.t.Error("unexpected role mutation")
	}
	s.roleUpdates.Add(1)
}
func (s *productProjects) CreateToken(_ context.Context, q *projectapi.ProjectTokenCreateRequest) (*projectapi.ProjectTokenResponse, error) {
	require.Equal(s.t, "roles", q.Project)
	require.Equal(s.t, "reader", q.Role)
	require.Equal(s.t, "run", q.Id)
	require.EqualValues(s.t, 86400, q.ExpiresIn)
	// Opaque signature is disposable. The CLI only displays the metadata on the token returned by the service.
	enc := base64.RawURLEncoding.EncodeToString
	token := enc([]byte(`{"alg":"HS256"}`)) + "." + enc([]byte(`{"sub":"proj:roles:reader","jti":"run","iat":1234}`)) + "." + rand.Text()
	s.createdTokens.Add(1)
	return &projectapi.ProjectTokenResponse{Token: token}, nil
}
func (s *productProjects) DeleteToken(_ context.Context, q *projectapi.ProjectTokenDeleteRequest) (*projectapi.EmptyResponse, error) {
	require.Equal(s.t, "roles", q.Project)
	require.Equal(s.t, "reader", q.Role)
	require.EqualValues(s.t, 9007199254740993, q.Iat)
	s.deletedTokens.Add(1)
	return &projectapi.EmptyResponse{}, nil
}
func productTestRoles(t *testing.T, check, fail func(...string) string) {
	t.Helper()
	role := func(args ...string) string { return check(slices.Concat([]string{"proj", "role"}, args)...) }
	require.Equal(t, "reader\n", role("list", "roles", "-o", "name"))
	require.Contains(t, role("get", "roles", "reader"), existingRolePolicy)
	require.Contains(t, role("list-token", "roles", "reader", "-u"), "9007199254740993")
	require.Contains(t, role("create", "roles", "new", "--description", "developers"), "created")
	require.Contains(t, role("create", "roles", "reader"), "already exists")
	require.Contains(t, role("delete", "roles", "reader"), "deleted")
	require.Contains(t, role("add-group", "roles", "reader", "new-group"), "added")
	require.Contains(t, role("remove-group", "roles", "reader", "engineering"), "removed")
	require.Empty(t, role("add-policy", "roles", "reader", "-r", "applications", "-a", "sync", "-o", "demo", "-p", "deny"))
	require.Empty(t, role("remove-policy", "roles", "reader", "-r", "logs", "-a", "get", "-o", "*"))
	require.Contains(t, fail("proj", "role", "add-policy", "roles", "reader", "-r", "accounts"), "project scoped")
	token := strings.TrimSpace(role("token-create", "roles", "reader", "-i", "run", "-e", "1d", "-t"))
	require.True(t, len(strings.Split(token, ".")) == 3, "expected a token without surrounding messages")
	require.Empty(t, role("token-delete", "roles", "reader", "9007199254740993"))
}
