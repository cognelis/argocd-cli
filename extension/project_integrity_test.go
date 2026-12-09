package commands

import (
	"slices"
	"strings"
	"testing"

	appv1 "github.com/argoproj/argo-cd/v3/pkg/apis/application/v1alpha1"
	"github.com/stretchr/testify/require"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const productSigningKey = "0123456789ABCDEF"

func productIntegrityProject() *appv1.AppProject {
	policy := &appv1.SourceIntegrityGitPolicy{Repos: []appv1.SourceIntegrityGitPolicyRepo{{URL: "existing"}}, GPG: &appv1.SourceIntegrityGitPolicyGPG{Mode: "head", Keys: []string{productSigningKey}}}
	return &appv1.AppProject{ObjectMeta: meta.ObjectMeta{Name: "integrity", ResourceVersion: "101"}, Spec: appv1.AppProjectSpec{
		Description: "keep", SignatureKeys: []appv1.SignatureKey{{KeyID: productSigningKey}},
		SourceIntegrity: &appv1.SourceIntegrity{Git: &appv1.SourceIntegrityGit{Policies: []*appv1.SourceIntegrityGitPolicy{policy}}},
	}}
}
func (s *productProjects) checkIntegrityUpdate(p *appv1.AppProject) {
	require.Equal(s.t, "101", p.ResourceVersion)
	require.Equal(s.t, "keep", p.Spec.Description)
	if len(p.Spec.SignatureKeys) == 1 && p.Spec.SourceIntegrity != nil {
		policies := p.Spec.SourceIntegrity.Git.Policies
		last := policies[len(policies)-1]
		require.Equal(s.t, []string{productSigningKey}, last.GPG.Keys)
		require.Equal(s.t, "strict", string(last.GPG.Mode))
		require.Equal(s.t, []appv1.SourceIntegrityGitPolicyRepo{{URL: "new/*"}}, last.Repos)
	} else if len(p.Spec.SignatureKeys) != 1 {
		require.Equal(s.t, productIntegrityProject().Spec.SourceIntegrity, p.Spec.SourceIntegrity)
	} else {
		require.Nil(s.t, p.Spec.SourceIntegrity)
	}
	s.integrityUpdates.Add(1)
}
func productTestIntegrity(t *testing.T, check, fail func(...string) string) {
	t.Helper()
	base := []string{"project", "source-integrity", "git", "policies"}
	run := func(args ...string) string { return check(slices.Concat(base, args)...) }
	issue := func(args ...string) string { return fail(slices.Concat(base, args)...) }
	require.Contains(t, run("list", "integrity"), productSigningKey)
	fingerprint := strings.Repeat("0", 24) + productSigningKey
	out := run("add", "integrity", "--gpg-mode", "strict", "--gpg-key", fingerprint, "--repo-url", "new/*")
	require.Contains(t, out, "new/*")
	require.NotContains(t, out, "Warning")
	require.Contains(t, run("update", "integrity", "0", "-y", "--gpg-mode", "strict", "--delete-repo-url", "existing", "--add-repo-url", "new/*", "--add-gpg-key", fingerprint), "new/*")
	require.Empty(t, run("delete", "integrity", "0", "0", "-y"))
	require.Contains(t, issue("delete", "integrity", "1", "-y"), "invalid policy ID")
	require.Contains(t, issue("update", "integrity", "0", "--gpg-key", productSigningKey, "--add-gpg-key", productSigningKey, "-y"), "conflicts")
	require.Contains(t, issue("add", "integrity", "--gpg-mode", "strict", "--gpg-key", "short"), "invalid GnuPG")
	require.Contains(t, check("proj", "add-signature-key", "integrity", "FEDCBA9876543210"), "deprecated")
	require.Contains(t, check("proj", "remove-signature-key", "integrity", productSigningKey), "deprecated")
}
