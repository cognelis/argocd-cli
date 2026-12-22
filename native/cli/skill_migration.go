package commands

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	assets "github.com/cognelis/argocd-cli"
	"github.com/spf13/cobra"
)

// Each digest includes all relative names, directory entries and file contents
// in the tagged skills/argocd-cli tree. Older releases lack a version header.
var releasedSkillTrees = map[string]string{
	"71f3f4740e67a52ba18b1a54200f8ad955700d685a7b035b99b1f43dbdf4f75c": "v0.1.0, v0.1.1",
	"366f2862218ec815fd54760abc442e93c6ca49660e3f1606a7ade3e8125a420a": "v0.2.0",
	"8f6511994b58724a16c7de54ca7d18d90c0f7037368a9656a0e16e2c694342ac": "v0.2.1, v0.2.2",
	"d127e87b2edc1e3984a0565e4d9c529711efbcf075aa78d8b9fc4a112c2300f1": "v0.3.0",
	"b9ef81702334999a94f824a47e7016e75ab6fd9b15cbcb4bc1c103ea838e941d": "v0.4.0",
	"324ce94744ae10299952b95c485a46d79c365d183d2ed439bd7f50b208a32f94": "v0.4.1",
	"81ef5011aee6d180dac496c7ecc8cf424495766fe080384b4c6d8d6750e6841d": "v0.4.2",
	"46258c84523b67b16486940da458a2f6b11d8d43d72b1da3152e51bb73b235bf": "v0.4.3",
	"391493a58438e796bd34c786b1f29fd205fc3ee123f155b8792f67131e90ac89": "v0.5.0",
	"bb4d88e12b8c898441549e0c1425f8b7b7e375416b271e45b3ce188def68358f": "v0.5.1",
	"ee2c9223ad38b4e0b225b2eb685d558eed8c1c553d200451cc2526da3809fb3a": "v0.6.0",
}

func skillDigest(tree fs.FS) (string, error) {
	hash := sha256.New()
	err := fs.WalkDir(tree, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || name == "." {
			return err
		}
		if d.IsDir() {
			fmt.Fprintf(hash, "%s\x00dir\n", name)
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() || info.Size() > 1<<20 {
			return fmt.Errorf("unsafe or unexpected legacy Skill entry: %s", name)
		}
		data, err := fs.ReadFile(tree, name)
		if err != nil {
			return err
		}
		fmt.Fprintf(hash, "%s\x00%x\n", name, sha256.Sum256(data))
		return nil
	})
	return fmt.Sprintf("%x", hash.Sum(nil)), err
}

func checkMigrationPath(root string) error {
	for _, part := range []string{filepath.Dir(root), root, filepath.Join(root, "argocd-cli")} {
		info, err := os.Lstat(part)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return fmt.Errorf("unsafe Skill directory: %s", part)
		}
	}
	return nil
}

func migrateSkill(dryRun bool) (map[string]string, error) {
	paths, err := localSkillPaths()
	if err != nil {
		return nil, err
	}
	if paths.isolated {
		return nil, productUsage("custom CODEX_HOME is isolated; unset it to migrate the default ~/.codex installation")
	}
	for _, root := range []string{paths.legacy, paths.shared} {
		if err := checkMigrationPath(root); err != nil {
			return nil, err
		}
	}
	old := filepath.Join(paths.legacy, "argocd-cli")
	dest := filepath.Join(paths.shared, "argocd-cli")
	result := map[string]string{"source": old, "path": dest, "status": "planned"}
	if !skillExists(paths.legacy) {
		result["status"] = "no-legacy"
		return result, nil
	}
	if skillExists(paths.shared) {
		return nil, fmt.Errorf("both legacy and shared Skills exist; review %s and %s before migration", old, dest)
	}
	bundle, err := fs.Sub(assets.Bundle, "skills/argocd-cli")
	if err != nil {
		return nil, err
	}
	want, err := skillDigest(bundle)
	if err != nil {
		return nil, err
	}
	digest, err := skillDigest(os.DirFS(old))
	if err != nil {
		return nil, err
	}
	version, known := releasedSkillTrees[digest]
	if digest == want {
		version = productVersion
	} else if !known {
		return nil, fmt.Errorf("unrecognized or modified legacy Skill at %s; review local changes, missing and extra files before migration", old)
	}
	result["sourceVersion"] = version
	if dryRun {
		return result, nil
	}

	// Stage and verify outside both discovery roots. Keep the old tree intact
	// on its own filesystem, including on a failed final rename.
	if err := os.MkdirAll(paths.shared, 0700); err != nil {
		return nil, err
	}
	stage, err := os.MkdirTemp(filepath.Dir(paths.shared), ".argocd-stage-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(stage)
	if _, err := manageSkillRoots(skillLocations{{Target: "agents", Path: stage}}, true); err != nil {
		return nil, err
	}
	staged := filepath.Join(stage, "argocd-cli")
	if got, err := skillDigest(os.DirFS(staged)); err != nil || got != want {
		return nil, errors.New("staged Skill verification failed")
	}
	backup, err := os.MkdirTemp(filepath.Dir(paths.legacy), "argocd-cli-backup-")
	if err != nil {
		return nil, err
	}
	saved := filepath.Join(backup, "argocd-cli")
	if err := os.Rename(old, saved); err != nil {
		return nil, err
	}
	rollback := func(reason error) (map[string]string, error) {
		if skillExists(paths.legacy) {
			return nil, fmt.Errorf("%w; original preserved in %s", reason, saved)
		}
		return nil, errors.Join(reason, os.Rename(saved, old))
	}
	if got, err := skillDigest(os.DirFS(saved)); err != nil || got != digest || skillExists(paths.shared) {
		return rollback(errors.New("Skill directories changed during migration"))
	}
	if err := os.Rename(staged, dest); err != nil {
		return rollback(err)
	}
	result["backup"] = saved
	result["status"] = "migrated"
	return result, nil
}

func skillMigrationCommand() *cobra.Command {
	var dryRun bool
	cmd := productCmd("migrate", "Move a verified legacy Codex Skill to the shared directory", 0, func(c *cobra.Command, _ []string) error {
		if output, _ := c.Flags().GetString("out-file"); output != "" {
			paths, err := localSkillPaths()
			if err != nil {
				return err
			}
			// Migration verifies the entire tree, including unexpected entries.
			reserved := []string{filepath.Join(paths.legacy, "argocd-cli"), filepath.Join(paths.shared, "argocd-cli")}
			if err := checkReservedPaths(output, reserved, "--out-file conflicts with Skill migration"); err != nil {
				return err
			}
		}
		result, err := migrateSkill(dryRun)
		if err != nil {
			return err
		}
		return productOutput(c, result)
	})
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Validate the source and destination without writing")
	return cmd
}
