package commands

import (
	"context"
	"crypto/rand"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	repocredsapi "github.com/argoproj/argo-cd/v3/pkg/apiclient/repocreds"
	repoapi "github.com/argoproj/argo-cd/v3/pkg/apiclient/repository"
	appv1 "github.com/argoproj/argo-cd/v3/pkg/apis/application/v1alpha1"
	"github.com/grpc-ecosystem/grpc-gateway/runtime"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
)

const productRepoURL = "https://git.example.invalid/team/a+b.git"

type productRepos struct {
	repoapi.UnimplementedRepositoryServiceServer
	repocredsapi.UnimplementedRepoCredsServiceServer
	t                                                    *testing.T
	creates, templates, deletes, templateDeletes, checks atomic.Int32
}

func productRegisterRepos(t *testing.T, rpc *grpc.Server, gateway *runtime.ServeMux) *productRepos {
	s := &productRepos{t: t}
	repoapi.RegisterRepositoryServiceServer(rpc, s)
	repocredsapi.RegisterRepoCredsServiceServer(rpc, s)
	require.NoError(t, repoapi.RegisterRepositoryServiceHandlerServer(t.Context(), gateway, s))
	require.NoError(t, repocredsapi.RegisterRepoCredsServiceHandlerServer(t.Context(), gateway, s))
	return s
}

// The Argo HTTP server keeps escaped repository URLs in one gateway segment and unescapes them before dispatch.
func productRepoAddress(s string) string {
	if strings.Contains(s, "%2F") {
		r, err := url.QueryUnescape(s)
		if err == nil {
			return r
		}
	}
	return s
}
func (s *productRepos) ListRepositories(_ context.Context, q *repoapi.RepoQuery) (*appv1.RepositoryList, error) {
	require.True(s.t, q.ForceRefresh)
	return &appv1.RepositoryList{Items: appv1.Repositories{{Repo: productRepoURL, InheritedCreds: true}}}, nil
}
func (s *productRepos) Get(_ context.Context, q *repoapi.RepoQuery) (*appv1.Repository, error) {
	require.Equal(s.t, productRepoURL, productRepoAddress(q.Repo))
	require.Equal(s.t, "ops", q.AppProject)
	return &appv1.Repository{Repo: productRepoURL, Type: "git", Depth: 9007199254740993}, nil
}
func (s *productRepos) ValidateAccess(_ context.Context, q *repoapi.RepoAccessQuery) (*repoapi.RepoResponse, error) {
	require.Equal(s.t, "example.invalid", q.Repo)
	require.Equal(s.t, "ops", q.Project)
	s.checks.Add(1)
	return &repoapi.RepoResponse{}, nil
}
func (s *productRepos) CreateRepository(_ context.Context, q *repoapi.RepoCreateRequest) (*appv1.Repository, error) {
	r := q.Repo
	require.True(s.t, q.Upsert)
	if r.Project != "" {
		require.Equal(s.t, "ops", r.Project)
	} else {
		require.Equal(s.t, productRepoURL, r.Repo)
		require.EqualValues(s.t, 9007199254740993, r.Depth)
		require.True(s.t, r.EnableLFS)
		require.True(s.t, r.WebhookManifestCacheWarmDisabled)
		require.NotEmpty(s.t, r.BearerToken)
	}
	s.creates.Add(1)
	return &appv1.Repository{Repo: r.Repo}, nil
}
func (s *productRepos) DeleteRepository(_ context.Context, q *repoapi.RepoQuery) (*repoapi.RepoResponse, error) {
	require.Equal(s.t, productRepoURL, productRepoAddress(q.Repo))
	require.Equal(s.t, "ops", q.AppProject)
	s.deletes.Add(1)
	return &repoapi.RepoResponse{}, nil
}
func (s *productRepos) ListRepositoryCredentials(context.Context, *repocredsapi.RepoCredsQuery) (*appv1.RepoCredsList, error) {
	return &appv1.RepoCredsList{Items: []appv1.RepoCreds{{URL: productRepoURL, Username: "reader"}}}, nil
}
func (s *productRepos) CreateRepositoryCredentials(_ context.Context, q *repocredsapi.RepoCredsCreateRequest) (*appv1.RepoCreds, error) {
	require.True(s.t, q.Upsert)
	require.Equal(s.t, productRepoURL, q.Creds.URL)
	require.EqualValues(s.t, 9007199254740993, q.Creds.GithubAppId)
	require.NotEmpty(s.t, q.Creds.GithubAppPrivateKey)
	s.templates.Add(1)
	return &appv1.RepoCreds{URL: q.Creds.URL}, nil
}
func (s *productRepos) DeleteRepositoryCredentials(_ context.Context, q *repocredsapi.RepoCredsDeleteRequest) (*repocredsapi.RepoCredsResponse, error) {
	require.Equal(s.t, productRepoURL, productRepoAddress(q.Url))
	s.templateDeletes.Add(1)
	return &repocredsapi.RepoCredsResponse{}, nil
}
func productTestRepos(t *testing.T, check, fail func(...string) string) {
	key := filepath.Join(t.TempDir(), "ephemeral")
	value := rand.Text()
	require.NoError(t, os.WriteFile(key, []byte(value), 0600))
	require.Contains(t, check("repo", "list", "--refresh", "hard"), "inherited")
	require.Contains(t, check("repo", "get", productRepoURL, "--project", "ops", "-o", "json"), "9007199254740993")
	output := check("repo", "add", productRepoURL, "--upsert", "--depth", "9007199254740993", "--bearer-token", value, "--enable-lfs", "--webhook-manifest-cache-warm-disabled")
	require.Contains(t, output, productRepoURL)
	require.False(t, strings.Contains(output, value), "unexpected secret in output")
	require.Contains(t, check("repo", "add", "example.invalid", "--project", "ops", "--upsert"), "added")
	require.Contains(t, check("repo", "rm", productRepoURL, "--project", "ops"), "removed")
	require.Equal(t, productRepoURL+"\n", check("repocreds", "list", "-o", "url"))
	require.Contains(t, check("repocreds", "add", productRepoURL, "--github-app-id", "9007199254740993", "--github-app-private-key-path", key, "--upsert"), "added")
	require.Contains(t, check("repocreds", "rm", productRepoURL), "removed")
	require.Contains(t, fail("repo", "add", productRepoURL, "--tls-client-cert-path", key), "together")
	require.Contains(t, fail("repocreds", "add", "http://git.invalid", "--bearer-token", value), "HTTPS")
}

// The official gateway binds these legacy RPC names to the same REST routes.
func (s *productRepos) List(ctx context.Context, q *repoapi.RepoQuery) (*appv1.RepositoryList, error) {
	return s.ListRepositories(ctx, q)
}
func (s *productRepos) Create(ctx context.Context, q *repoapi.RepoCreateRequest) (*appv1.Repository, error) {
	return s.CreateRepository(ctx, q)
}
func (s *productRepos) Delete(ctx context.Context, q *repoapi.RepoQuery) (*repoapi.RepoResponse, error) {
	return s.DeleteRepository(ctx, q)
}
