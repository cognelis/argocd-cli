package commands

import (
	"bytes"
	"errors"
	"fmt"
	assets "github.com/cognelis/argocd-cli"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"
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

type productSkillReport struct {
	Directories map[string]string             `json:"directories"`
	Files       map[string][]productSkillFile `json:"files"`
	Targets     map[string]string             `json:"targets"`
	Version     string                        `json:"version"`
}

func productSkillState(target string, install bool) (*productSkillReport, error) {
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
	paths := map[string]string{}
	states := map[string]string{}
	files := map[string][]productSkillFile{}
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
		dir := filepath.Join(base, "skills", "argocd-cli")
		paths[name] = dir
		states[name] = "current"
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
				} else if !bytes.Equal(b, expected) {
					state = "modified"
				}
			}
			if state != "current" {
				states[name] = state
			}
			if install && state != "current" && state != "missing" && state != "modified" {
				return fmt.Errorf("%s at %s", state, p)
			}
			files[name] = append(files[name], productSkillFile{rel, state})
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	if install {
		type stagedFile struct{ tmp, path string }
		var staged []stagedFile
		for _, name := range targets {
			for i, f := range files[name] {
				if f.State == "current" {
					continue
				}
				b, err := fs.ReadFile(bundle, f.Path)
				if err != nil {
					return nil, err
				}
				path := filepath.Join(paths[name], f.Path)
				tmp, err := productStageFile(path, b)
				if err != nil {
					return nil, err
				}
				defer os.Remove(tmp)
				staged = append(staged, stagedFile{tmp, path})
				files[name][i].State = "current"
			}
			states[name] = "current"
		}
		for _, f := range staged {
			if err := os.Rename(f.tmp, f.path); err != nil {
				return nil, err
			}
		}
	}
	return &productSkillReport{Directories: paths, Files: files, Targets: states, Version: productVersion}, nil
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
