package commands

import (
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	assets "github.com/cognelis/argocd-cli"
)

// Exercise the actual published trees when the checkout has release tags.
// The package smoke test also covers migration in shallow and source-only builds.
func TestMigrateReleasedSkills(t *testing.T) {
	bundle, err := fs.Sub(assets.Bundle, "skills/argocd-cli")
	if err != nil {
		t.Fatal(err)
	}
	want, err := skillDigest(bundle)
	if err != nil {
		t.Fatal(err)
	}
	for _, tag := range []string{"v0.1.0", "v0.1.1", "v0.2.0", "v0.2.1", "v0.2.2", "v0.3.0", "v0.4.0", "v0.4.1", "v0.4.2", "v0.4.3", "v0.5.0", "v0.5.1", "v0.6.0"} {
		t.Run(tag, func(t *testing.T) {
			ref := "refs/tags/" + tag
			if exec.Command("git", "show-ref", "--verify", "--quiet", ref).Run() != nil {
				t.Skip("release tag unavailable in this checkout")
			}
			rev := ref + ":skills/argocd-cli"
			names, err := exec.Command("git", "ls-tree", "-rz", "--full-tree", "--name-only", rev).Output()
			if err != nil {
				t.Fatal(err)
			}
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("CODEX_HOME", "")
			old := filepath.Join(home, ".codex", "skills", "argocd-cli")
			for _, name := range strings.Split(strings.TrimSuffix(string(names), "\x00"), "\x00") {
				if !fs.ValidPath(name) {
					t.Fatalf("invalid release entry %q", name)
				}
				content, err := exec.Command("git", "show", rev+"/"+name).Output()
				if err != nil {
					t.Fatal(err)
				}
				path := filepath.Join(old, name)
				if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, content, 0600); err != nil {
					t.Fatal(err)
				}
			}
			before, err := skillDigest(os.DirFS(old))
			if err != nil {
				t.Fatal(err)
			}
			plan, err := migrateSkill(true)
			if err != nil || plan["status"] != "planned" || !strings.Contains(plan["sourceVersion"], tag) {
				t.Fatalf("migration preview: %v, %v", plan, err)
			}
			result, err := migrateSkill(false)
			if err != nil || result["status"] != "migrated" {
				t.Fatalf("migration: %v, %v", result, err)
			}
			for key, digest := range map[string]string{"backup": before, "path": want} {
				if got, err := skillDigest(os.DirFS(result[key])); err != nil || got != digest {
					t.Fatalf("%s digest: %s, expected %s, error %v", key, got, digest, err)
				}
			}
		})
	}
}
