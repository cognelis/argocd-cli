package commands

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	assets "github.com/cognelis/argocd-cli"
	"github.com/spf13/cobra"
	"sigs.k8s.io/yaml"
)

var sharedSkillTargets = []string{"agents", "codex", "cursor", "gemini", "copilot", "opencode", "kimi", "qwen", "cline", "kiro", "zed", "junie", "amp", "droid", "kilo", "pi", "openclaw", "devin"}
var dedicatedSkillTargets = map[string]string{
	"claude":      ".claude",
	"antigravity": ".gemini/config",
	"trae-cn":     ".trae-cn",
	"trae":        ".trae",
	"codebuddy":   ".codebuddy",
	"hermes":      ".hermes",
	"qoder":       ".qoder",
	"windsurf":    ".codeium/windsurf",
}

func skillTargetNames() []string {
	names := append([]string{"all", "both"}, sharedSkillTargets...)
	return append(names, slices.Sorted(maps.Keys(dedicatedSkillTargets))...)
}

func productTargets(target string) ([]string, error) {
	if target == "both" || target == "all" {
		return []string{"codex", "claude"}, nil
	}
	if _, ok := dedicatedSkillTargets[target]; ok || slices.Contains(sharedSkillTargets, target) {
		return []string{target}, nil
	}
	return nil, productUsage("unknown Skill target; run skills targets")
}

type skillLocation struct {
	Target string `json:"target"`
	Path   string `json:"path"`
	Notice string `json:"notice,omitempty"`
}

type skillLocations []skillLocation

type skillPaths struct {
	home, shared, legacy string
	isolated             bool
}

func localSkillPaths() (skillPaths, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return skillPaths{}, err
	}
	home, err = filepath.Abs(home)
	if err != nil {
		return skillPaths{}, err
	}
	base := filepath.Join(home, ".codex")
	configured := os.Getenv("CODEX_HOME")
	if configured != "" {
		configured, err = filepath.Abs(configured)
		if err != nil {
			return skillPaths{}, err
		}
	}
	isolated := configured != "" && configured != base
	if isolated {
		base = configured
	}
	return skillPaths{home, filepath.Join(home, ".agents", "skills"), filepath.Join(base, "skills"), isolated}, nil
}

func skillExists(root string) bool {
	_, err := os.Lstat(filepath.Join(root, "argocd-cli"))
	return !errors.Is(err, fs.ErrNotExist)
}

func (p skillPaths) location(name string) (skillLocation, error) {
	loc := skillLocation{Target: name, Path: p.shared}
	if sub, ok := dedicatedSkillTargets[name]; ok {
		base := filepath.Join(p.home, sub)
		if name == "claude" && os.Getenv("CLAUDE_CONFIG_DIR") != "" {
			var err error
			base, err = filepath.Abs(os.Getenv("CLAUDE_CONFIG_DIR"))
			if err != nil {
				return loc, err
			}
		}
		loc.Path = filepath.Join(base, "skills")
	} else if name == "codex" && (p.isolated || skillExists(p.legacy)) {
		loc.Path = p.legacy
	}
	return loc, nil
}

func (p skillPaths) selectRoots(target, dir string, install bool) (skillLocations, error) {
	names, err := productTargets(target)
	if err != nil {
		return nil, err
	}
	var roots skillLocations
	for _, name := range names {
		loc, err := p.location(name)
		if err != nil {
			return nil, err
		}
		if dir != "" {
			loc.Target = "custom"
			loc.Path, err = filepath.Abs(dir)
			if err != nil {
				return nil, err
			}
		}
		if !p.isolated && skillExists(p.legacy) && (loc.Path == p.shared || loc.Path == p.legacy) {
			duplicate := skillExists(p.shared)
			if duplicate || loc.Path == p.shared {
				loc.Notice = "Legacy Codex Skill exists. Review both paths before writing. Use skills migrate --dry-run for a single old copy."
				if install {
					return nil, fmt.Errorf("%s Legacy: %s, shared: %s", loc.Notice, p.legacy, p.shared)
				}
				if duplicate && loc.Target == "codex" {
					roots = append(roots, skillLocation{Target: "agents", Path: p.shared, Notice: loc.Notice})
				}
			} else {
				loc.Notice = "Using legacy Codex directory. Preview migration with skills migrate --dry-run."
			}
		}
		if !slices.ContainsFunc(roots, func(other skillLocation) bool { return other.Path == loc.Path }) {
			roots = append(roots, loc)
		}
		if dir != "" {
			break
		}
	}
	return roots, nil
}

type productSkillFile struct {
	Path  string `json:"path"`
	State string `json:"state"`
}

type productSkillTarget struct {
	Notice           string             `json:"notice,omitempty"`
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

// Check the complete selection before any install, including absent references.
func checkSkillOutput(output string, targets skillLocations) error {
	if output == "" {
		return nil
	}
	var reserved []string
	err := fs.WalkDir(assets.Bundle, "skills/argocd-cli", func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		for _, target := range targets {
			reserved = append(reserved, filepath.Join(target.Path, filepath.FromSlash(strings.TrimPrefix(name, "skills/"))))
		}
		return nil
	})
	if err != nil {
		return err
	}
	return checkReservedPaths(output, reserved, "--out-file conflicts with managed Skill files")
}

func productSkillState(target, dir string, install bool, output string) (productSkillReport, error) {
	paths, err := localSkillPaths()
	if err != nil {
		return nil, err
	}
	targets, err := paths.selectRoots(target, dir, install)
	if err != nil {
		return nil, err
	}
	if err := checkSkillOutput(output, targets); err != nil {
		return nil, err
	}
	return manageSkillRoots(targets, install)
}

func manageSkillRoots(targets skillLocations, install bool) (productSkillReport, error) {
	bundle, err := fs.Sub(assets.Bundle, "skills/argocd-cli")
	if err != nil {
		return nil, err
	}
	var report productSkillReport
	for _, loc := range targets {
		base := filepath.Dir(loc.Path)
		dir := filepath.Join(loc.Path, "argocd-cli")
		row := productSkillTarget{
			Agent: loc.Target, Notice: loc.Notice, Skill: "argocd-cli", Path: dir, FilePath: filepath.Join(dir, "SKILL.md"),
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
	g.AddCommand(productCmd("targets", "List Skill targets and directories", 0, func(c *cobra.Command, _ []string) error {
		paths, err := localSkillPaths()
		if err != nil {
			return err
		}
		var rows skillLocations
		for _, name := range skillTargetNames()[2:] {
			loc, err := paths.location(name)
			if err != nil {
				return err
			}
			rows = append(rows, loc)
		}
		return productOutput(c, rows)
	}))
	g.AddCommand(skillMigrationCommand())
	for _, name := range []string{"status", "install"} {
		var target, dir string
		var dryRun, check bool
		c := productCmd(name, name+" bundled Skill", 0, func(c *cobra.Command, _ []string) error {
			if c.Flags().Changed("dir") && (strings.TrimSpace(dir) == "" || c.Flags().Changed("target")) {
				return productUsage("use a nonempty --dir without --target")
			}
			output, _ := c.Flags().GetString("out-file")
			data, err := productSkillState(target, dir, c.Name() == "install" && !dryRun, output)
			if err != nil {
				return err
			}
			if err := productOutput(c, data); err != nil {
				return err
			}
			if check && slices.ContainsFunc(data, func(row productSkillTarget) bool { return row.Status != "current" }) {
				return productExitStatus(1)
			}
			return nil
		})
		c.Flags().StringVar(&target, "target", "both", "agents, codex, claude, all, both or a name from skills targets")
		c.Flags().StringVar(&dir, "dir", "", "Choose a skills root directory instead of --target")
		_ = c.MarkFlagDirname("dir")
		if name == "install" {
			c.Flags().BoolVar(&dryRun, "dry-run", false, "Preview Skill file differences without writing")
		} else {
			c.Flags().BoolVar(&check, "check", false, "Exit 1 after reporting any missing, different or unreadable Skill")
		}
		g.AddCommand(c)
	}
	return g
}
