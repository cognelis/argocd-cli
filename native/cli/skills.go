package commands

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	assets "github.com/cognelis/argocd-cli"
	"github.com/spf13/cobra"
	"sigs.k8s.io/yaml"
)

func productTargets(target string) ([]string, error) {
	switch target {
	case "codex", "claude":
		return []string{target}, nil
	case "both", "all":
		return []string{"codex", "claude"}, nil
	}
	return nil, productUsage("choose codex, claude or both")
}

type productSkillFile struct {
	Path  string `json:"path"`
	State string `json:"state"`
}

type productSkillTarget struct {
	Agent            string             `json:"agent"`
	Skill            string             `json:"skill"`
	Path             string             `json:"path"`
	Status           string             `json:"status"`
	FilePath         string             `json:"filePath"`
	BundledVersion   string             `json:"bundledVersion"`
	InstalledVersion *string            `json:"installedVersion"`
	MissingFiles     []string           `json:"missingFiles"`
	UnreadableFiles  []string           `json:"unreadableFiles"`
	ChangedFiles     []string           `json:"changedFiles"`
	Files            []productSkillFile `json:"files"`
}

type productSkillReport []productSkillTarget

func productSkillState(target string, install bool) (productSkillReport, error) {
	targets, err := productTargets(target)
	if err != nil {
		return nil, err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	bundle, err := fs.Sub(assets.Bundle, "skills/argocd-cli")
	if err != nil {
		return nil, err
	}
	var report productSkillReport
	for _, name := range targets {
		base := os.Getenv("CODEX_HOME")
		fallback := ".codex"
		if name == "claude" {
			base = os.Getenv("CLAUDE_CONFIG_DIR")
			fallback = ".claude"
		}
		if base == "" {
			base = filepath.Join(home, fallback)
		}
		base, err = filepath.Abs(base)
		if err != nil {
			return nil, err
		}
		dir := filepath.Join(base, "skills", "argocd-cli")
		row := productSkillTarget{
			Agent: name, Skill: "argocd-cli", Path: dir, FilePath: filepath.Join(dir, "SKILL.md"),
			BundledVersion: productVersion, ChangedFiles: []string{}, MissingFiles: []string{}, UnreadableFiles: []string{},
		}
		err := fs.WalkDir(bundle, ".", func(rel string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				return nil
			}
			p := filepath.Join(dir, filepath.FromSlash(rel))
			state := "current"
			for node := p; ; node = filepath.Dir(node) {
				fi, err := os.Lstat(node)
				switch {
				case errors.Is(err, os.ErrNotExist):
					if state == "current" {
						state = "missing"
					}
				case err != nil:
					state = "unreadable"
				case fi.Mode()&os.ModeSymlink != 0:
					state = "symlink"
				case node == p && !fi.Mode().IsRegular() || node != p && !fi.IsDir():
					state = "unexpected"
				}
				if node == base || filepath.Dir(node) == node {
					break
				}
			}
			if state == "current" {
				b, err := os.ReadFile(p)
				expected, e := fs.ReadFile(bundle, rel)
				if e != nil {
					return e
				}
				if err != nil {
					state = "unreadable"
				} else {
					if rel == "SKILL.md" {
						row.InstalledVersion = installedSkillVersion(b)
					}
					if !bytes.Equal(b, expected) {
						state = "modified"
					}
				}
			}
			switch state {
			case "modified":
				row.ChangedFiles = append(row.ChangedFiles, rel)
			case "missing":
				row.MissingFiles = append(row.MissingFiles, rel)
			case "symlink", "unexpected", "unreadable":
				if install {
					return fmt.Errorf("%s at %s", state, p)
				}
				row.UnreadableFiles = append(row.UnreadableFiles, rel)
			}
			row.Files = append(row.Files, productSkillFile{rel, state})
			return nil
		})
		if err != nil {
			return nil, err
		}
		switch {
		case len(row.UnreadableFiles) > 0:
			row.Status = "unreadable"
		case slices.Contains(row.MissingFiles, "SKILL.md"):
			row.Status = "missing"
		case len(row.MissingFiles)+len(row.ChangedFiles) > 0:
			row.Status = "different"
		default:
			row.Status = "current"
		}
		report = append(report, row)
	}
	if install {
		type stagedFile struct{ tmp, path string }
		var staged []stagedFile
		for i := range report {
			row := &report[i]
			for j, f := range row.Files {
				if f.State == "current" {
					continue
				}
				b, err := fs.ReadFile(bundle, f.Path)
				if err != nil {
					return nil, err
				}
				path := filepath.Join(row.Path, f.Path)
				tmp, err := productStageFile(path, b)
				if err != nil {
					return nil, err
				}
				defer os.Remove(tmp)
				staged = append(staged, stagedFile{tmp, path})
				row.Files[j].State = "current"
			}
			version := productVersion
			row.InstalledVersion = &version
			row.MissingFiles = row.MissingFiles[:0]
			row.ChangedFiles = row.ChangedFiles[:0]
			switch row.Status {
			case "current":
				row.Status = "unchanged"
			case "missing":
				row.Status = "installed"
			default:
				row.Status = "updated"
			}
		}
		for _, f := range staged {
			if err := os.Rename(f.tmp, f.path); err != nil {
				return nil, err
			}
		}
	}
	return report, nil
}

func installedSkillVersion(content []byte) *string {
	header, ok := strings.CutPrefix(strings.ReplaceAll(string(content), "\r\n", "\n"), "---\n")
	if !ok {
		return nil
	}
	header, _, ok = strings.Cut(header, "\n---\n")
	var meta struct{ Metadata struct{ Version string } }
	if !ok || yaml.Unmarshal([]byte(header), &meta) != nil || meta.Metadata.Version == "" {
		return nil
	}
	return &meta.Metadata.Version
}

func productSkills() *cobra.Command {
	g := &cobra.Command{Use: "skills", Aliases: []string{"skill"}, Short: "Inspect and install the bundled Agent Skill"}
	g.AddCommand(productCmd("show", "Print the bundled English Skill", 0, func(c *cobra.Command, _ []string) error {
		b, err := assets.Bundle.ReadFile("skills/argocd-cli/SKILL.md")
		if err != nil {
			return err
		}
		return productBytes(c, b)
	}))
	for _, name := range []string{"status", "install"} {
		var target string
		c := productCmd(name, name+" bundled Skill", 0, func(c *cobra.Command, _ []string) error {
			data, err := productSkillState(target, c.Name() == "install")
			if err != nil {
				return err
			}
			return productOutput(c, data)
		})
		c.Flags().StringVar(&target, "target", "both", "codex, claude or both")
		g.AddCommand(c)
	}
	return g
}
