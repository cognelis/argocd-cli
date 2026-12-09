package commands

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/google/shlex"
	"github.com/spf13/cobra"
	"sigs.k8s.io/yaml"
)

// The renderers run against the operator's local project. Do not pass Argo CD
// tokens or cluster credentials through the child environment or diagnostics.
func manifestTool(c *cobra.Command, dir, bin string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(c.Context(), bin, args...)
	cmd.Dir = dir
	for _, k := range []string{"PATH", "HOME", "TMPDIR", "LANG", "LC_ALL", "XDG_CACHE_HOME", "HELM_CACHE_HOME", "HELM_DATA_HOME", "HELM_CONFIG_HOME"} {
		if v, ok := os.LookupEnv(k); ok {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	data, err := cmd.Output()
	if errors.Is(err, exec.ErrNotFound) {
		return nil, fmt.Errorf("local rendering requires %s on PATH", bin)
	}
	if err != nil {
		return nil, fmt.Errorf("%s %s failed: %w", bin, args[0], err)
	}
	return data, nil
}

func (r localAppRenderer) repoFile(value string) (string, error) {
	var file string
	if strings.HasPrefix(value, "/") {
		file = filepath.Clean(strings.TrimLeft(value, "/"))
	} else {
		file = filepath.Join(r.dir, value)
	}
	if !filepath.IsLocal(file) {
		return "", errors.New("manifest path outside repository")
	}
	info, err := r.root.Stat(file)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("expected a regular manifest file")
	}
	return filepath.Join(r.root.Name(), file), nil
}
func (r localAppRenderer) helm(c *cobra.Command) ([]map[string]any, error) {
	h := r.source.Helm
	if h == nil {
		h = &appHelmSource{}
	}
	name, namespace, kube := h.ReleaseName, h.Namespace, h.KubeVersion
	if name == "" {
		name = r.instance
		if _, v, ok := strings.Cut(name, "_"); ok {
			name = v
		}
	}
	if namespace == "" {
		namespace = r.namespace
	}
	if kube == "" {
		kube = r.kubeVersion
	}
	args := []string{"template", ".", "--name-template", name}
	if namespace != "" {
		args = append(args, "--namespace", namespace)
	}
	if kube != "" {
		args = append(args, "--kube-version", kube)
	}
	for _, v := range h.Parameters {
		flag := "--set"
		if v.ForceString {
			flag = "--set-string"
		}
		args = append(args, flag, v.Name+"="+r.expand(v.Value))
	}
	for _, v := range h.FileParameters {
		file, err := r.repoFile(r.expand(v.Path))
		if err != nil {
			return nil, err
		}
		args = append(args, "--set-file", v.Name+"="+file)
	}
	for _, v := range h.ValueFiles {
		file, err := r.repoFile(r.expand(v))
		if h.IgnoreMissingValueFiles && errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		args = append(args, "--values", file)
	}
	if len(h.ValuesObject) > 0 || h.Values != "" {
		data := []byte(h.Values)
		if len(h.ValuesObject) > 0 {
			data = h.ValuesObject
		}
		tmp, err := os.CreateTemp("", "argocd-cli-values-*.yaml")
		if err != nil {
			return nil, err
		}
		defer os.Remove(tmp.Name())
		_, err = tmp.Write(data)
		closeErr := tmp.Close()
		if err != nil {
			return nil, err
		}
		if closeErr != nil {
			return nil, closeErr
		}
		args = append(args, "--values", tmp.Name())
	}
	versions := h.APIVersions
	if len(versions) == 0 {
		versions = r.apiVersions
	}
	for _, v := range versions {
		args = append(args, "--api-versions", v)
	}
	if !h.SkipCrds {
		args = append(args, "--include-crds")
	}
	if h.SkipTests {
		args = append(args, "--skip-tests")
	}
	if h.SkipSchemaValidation {
		args = append(args, "--skip-schema-validation")
	}
	data, err := manifestTool(c, r.appPath, "helm", args...)
	if err != nil {
		return nil, err
	}
	return nativeManifestDocuments(data)
}

// Kustomize edits the kustomization on disk. Stage local sources only when
// overrides are present, leaving the caller's files untouched.
func (r localAppRenderer) stageRepo(c *cobra.Command, dest string) error {
	return fs.WalkDir(r.root.FS(), ".", func(name string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := c.Context().Err(); err != nil {
			return err
		}
		target := filepath.Join(dest, filepath.FromSlash(name))
		if e.IsDir() {
			if name == "." {
				return nil
			}
			if e.Name() == ".git" {
				return fs.SkipDir
			}
			return os.Mkdir(target, 0700)
		}
		if e.Type()&fs.ModeSymlink != 0 {
			link, err := r.root.Readlink(name)
			if err != nil {
				return err
			}
			resolved := filepath.Clean(filepath.Join(filepath.Dir(name), link))
			if filepath.IsAbs(link) || !filepath.IsLocal(resolved) {
				return fmt.Errorf("link outside repository: %s", name)
			}
			return os.Symlink(link, target)
		}
		if !e.Type().IsRegular() {
			return nil
		}
		file, err := r.root.Open(name)
		if err != nil {
			return err
		}
		defer file.Close()
		dst, err := os.OpenFile(target, os.O_EXCL|os.O_WRONLY|os.O_CREATE, 0600)
		if err != nil {
			return err
		}
		_, err = io.Copy(dst, file)
		closeErr := dst.Close()
		if err != nil {
			return err
		}
		return closeErr
	})
}

var kustomizeVersionName = regexp.MustCompile(`^v?[0-9]+(\.[0-9]+){0,2}([-+][A-Za-z0-9.-]+)?$`)

func (r localAppRenderer) kustomize(c *cobra.Command) ([]map[string]any, error) {
	o := r.source.Kustomize
	if o == nil {
		o = &appKustomizeSource{}
	}
	bin := "kustomize"
	if o.Version != "" {
		if !kustomizeVersionName.MatchString(o.Version) {
			return nil, errors.New("invalid Kustomize version")
		}
		bin = "kustomize-" + o.Version
	}
	dir := r.appPath
	edits := [][]string{}
	for _, v := range []struct{ field, value string }{{"nameprefix", o.NamePrefix}, {"namesuffix", o.NameSuffix}, {"namespace", o.Namespace}} {
		if v.value != "" {
			edits = append(edits, []string{"edit", "set", v.field, "--", v.value})
		}
	}
	if len(o.Images) > 0 {
		args := []string{"edit", "set", "image", "--"}
		for _, v := range o.Images {
			args = append(args, r.expand(v))
		}
		edits = append(edits, args)
	}
	for _, v := range o.Replicas {
		name, _ := v["name"].(string)
		if name == "" || v["count"] == nil {
			return nil, errors.New("invalid Kustomize replica")
		}
		edits = append(edits, []string{"edit", "set", "replicas", "--", fmt.Sprintf("%s=%v", name, v["count"])})
	}
	for _, v := range []struct {
		kind          string
		values        map[string]string
		force, expand bool
	}{{"label", o.CommonLabels, o.ForceCommonLabels, true}, {"annotation", o.CommonAnnotations, o.ForceCommonAnnotations, o.CommonAnnotationsEnvsubst}} {
		if len(v.values) == 0 {
			continue
		}
		args := []string{"edit", "add", v.kind}
		if v.force {
			args = append(args, "--force")
		}
		if v.kind == "label" && o.LabelWithoutSelector {
			args = append(args, "--without-selector")
		}
		if v.kind == "label" && o.LabelIncludeTemplates {
			args = append(args, "--include-templates")
		}
		args = append(args, "--")
		for _, k := range slices.Sorted(maps.Keys(v.values)) {
			val := v.values[k]
			if v.expand {
				val = r.expand(val)
			}
			args = append(args, k+":"+val)
		}
		edits = append(edits, args)
	}
	if len(edits) > 0 || len(o.Patches) > 0 || len(o.Components) > 0 {
		if filepath.Dir(r.root.Name()) == r.root.Name() {
			return nil, errors.New("set --local-repo-root to the manifest repository when applying Kustomize overrides")
		}
		tmp, err := os.MkdirTemp("", "argocd-cli-kustomize-*")
		if err != nil {
			return nil, err
		}
		defer os.RemoveAll(tmp)
		if err := r.stageRepo(c, tmp); err != nil {
			return nil, err
		}
		dir = filepath.Join(tmp, r.dir)
		for _, args := range edits {
			if _, err := manifestTool(c, dir, bin, args...); err != nil {
				return nil, err
			}
		}
		for _, comp := range o.Components {
			relative := filepath.Join(r.dir, comp)
			if filepath.IsAbs(comp) || !filepath.IsLocal(relative) {
				return nil, errors.New("Kustomize component outside repository")
			}
			if _, err := r.root.Stat(relative); err != nil {
				if o.IgnoreMissingComponents && errors.Is(err, fs.ErrNotExist) {
					continue
				}
				return nil, err
			}
			if _, err := manifestTool(c, dir, bin, "edit", "add", "component", "--", comp); err != nil {
				return nil, err
			}
		}
		if len(o.Patches) > 0 {
			var file string
			for _, name := range []string{"kustomization.yaml", "kustomization.yml", "Kustomization"} {
				if _, err := os.Stat(filepath.Join(dir, name)); err == nil {
					file = filepath.Join(dir, name)
					break
				}
			}
			raw, err := os.ReadFile(file)
			if err != nil {
				return nil, err
			}
			config, err := parseManifest(raw)
			if err != nil {
				return nil, err
			}
			patches, err := ruleEntries(config, "patches")
			if err != nil {
				return nil, err
			}
			for _, patch := range o.Patches {
				if name, ok := patch["path"].(string); ok {
					if _, err := r.repoFile(name); err != nil {
						return nil, err
					}
				}
				patches = append(patches, patch)
			}
			config["patches"] = patches
			data, err := yaml.Marshal(config)
			if err != nil {
				return nil, err
			}
			if err := productWrite(file, data); err != nil {
				return nil, err
			}
		}
	}
	args := []string{"build", "."}
	opts, err := shlex.Split(r.settings.KustomizeOptions.BuildOptions)
	if err != nil {
		return nil, err
	}
	// Output paths, executables and plugins from server settings must not act on the operator's computer.
	for i := 0; i < len(opts); i++ {
		switch opts[i] {
		case "--enable-helm", "--enable-managedby":
			args = append(args, opts[i])
		case "--load-restrictor", "--reorder":
			if i+1 == len(opts) {
				return nil, errors.New("missing Kustomize option value")
			}
			args = append(args, opts[i:i+2]...)
			i++
		default:
			return nil, fmt.Errorf("unsupported local Kustomize build option %q", opts[i])
		}
	}
	if slices.Contains(args, "--enable-helm") {
		kube := o.KubeVersion
		if kube == "" {
			kube = r.kubeVersion
		}
		if kube != "" {
			args = append(args, "--helm-kube-version", kube)
		}
		versions := o.APIVersions
		if len(versions) == 0 {
			versions = r.apiVersions
		}
		for _, v := range versions {
			args = append(args, "--helm-api-versions", v)
		}
	}
	data, err := manifestTool(c, dir, bin, args...)
	if err != nil {
		return nil, err
	}
	return nativeManifestDocuments(data)
}
