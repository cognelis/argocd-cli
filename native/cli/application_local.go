package commands

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/gobwas/glob"
	jsonnet "github.com/google/go-jsonnet"
	"github.com/spf13/cobra"
)

type localAppRenderer struct {
	root                                           *os.Root
	dir, appPath, instance, namespace, kubeVersion string
	apiVersions                                    []string
	env                                            map[string]string
	source                                         appSource
	settings                                       struct {
		AppLabelKey, TrackingMethod, ControllerNamespace string
		KustomizeOptions                                 struct{ BuildOptions string }
	}
}

func (r localAppRenderer) expand(value string) string {
	return os.Expand(value, func(key string) string {
		if key == "$" {
			return "$"
		}
		return r.env[key]
	})
}

func renderLocalApp(c *cobra.Command, p *profileAPI, q map[string]string, app applicationRow) ([]map[string]any, error) {
	local, _ := c.Flags().GetString("local")
	base, _ := c.Flags().GetString("local-repo-root")
	dir, err := filepath.Abs(local)
	if err != nil {
		return nil, err
	}
	if !c.Flags().Changed("local-repo-root") {
		base = dir
		for parent := dir; parent != filepath.Dir(parent); parent = filepath.Dir(parent) {
			if _, err := os.Stat(filepath.Join(parent, ".git")); err == nil {
				base = parent
				break
			}
		}
	}
	base, err = filepath.Abs(base)
	if err != nil {
		return nil, err
	}
	relative, err := filepath.Rel(base, dir)
	if err != nil || !filepath.IsLocal(relative) {
		return nil, errors.New("application directory is outside --local-repo-root")
	}
	root, err := os.OpenRoot(base)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	r := localAppRenderer{root: root, dir: relative, appPath: dir, source: app.source(), instance: q["name"], namespace: app.Spec.Destination.Namespace}
	if err := p.client.Invoke(c.Context(), "/cluster.SettingsService/Get", p.token, nil, &r.settings); err != nil {
		return nil, err
	}
	var cluster struct {
		Info struct {
			ServerVersion string
			APIVersions   []string
		}
	}
	server := app.Spec.Destination.Server
	if server == "" {
		server = app.Spec.Destination.Name
	}
	if server == "" {
		return nil, errors.New("application has no destination cluster")
	}
	if err := p.client.Invoke(c.Context(), clusterService+"Get", p.token, clusterSelectorRequest(server), &cluster); err != nil {
		return nil, err
	}
	project := app.Spec.Project
	if project == "" {
		project = "default"
	}
	if err := p.client.Invoke(c.Context(), projectService+"GetDetailedProject", p.token, map[string]string{"name": project}, nil); err != nil {
		return nil, err
	}
	r.kubeVersion, r.apiVersions = cluster.Info.ServerVersion, cluster.Info.APIVersions
	if app.Metadata.Namespace != "" && app.Metadata.Namespace != r.settings.ControllerNamespace {
		r.instance = app.Metadata.Namespace + "_" + r.instance
	}
	src := r.source
	rev := src.TargetRevision
	r.env = map[string]string{"ARGOCD_APP_NAME": r.instance, "ARGOCD_APP_NAMESPACE": r.namespace, "ARGOCD_APP_PROJECT_NAME": project, "ARGOCD_APP_REVISION": rev,
		"ARGOCD_APP_REVISION_SHORT": rev[:min(7, len(rev))], "ARGOCD_APP_REVISION_SHORT_8": rev[:min(8, len(rev))], "ARGOCD_APP_SOURCE_REPO_URL": src.RepoURL, "ARGOCD_APP_SOURCE_PATH": src.Path, "ARGOCD_APP_SOURCE_TARGET_REVISION": rev}
	return r.render(c)
}

func (r localAppRenderer) render(c *cobra.Command) ([]map[string]any, error) {
	files, err := fs.ReadDir(r.root.FS(), filepath.ToSlash(r.dir))
	if err != nil {
		return nil, err
	}
	mode := ""
	for _, entry := range []struct {
		enabled bool
		kind    string
	}{{r.source.Helm != nil, "Helm"}, {r.source.Kustomize != nil, "Kustomize"}, {r.source.Directory != nil, "Directory"}, {r.source.Plugin != nil, "Plugin"}} {
		if entry.enabled {
			if mode != "" {
				return nil, errors.New("multiple manifest generators configured")
			}
			mode = entry.kind
		}
	}
	if mode == "" {
		mode = "Directory"
		for _, f := range files {
			switch f.Name() {
			case "Chart.yaml":
				if mode != "Kustomize" {
					mode = "Helm"
				}
			case "Kustomization", "kustomization.yaml", "kustomization.yml":
				mode = "Kustomize"
			}
		}
	}
	var docs []map[string]any
	switch mode {
	case "Helm":
		docs, err = r.helm(c)
	case "Kustomize":
		docs, err = r.kustomize(c)
	case "Plugin":
		return nil, errors.New("local rendering requires a local manifest generator; configure server-side generation to use a repo-server plugin")
	default:
		docs, err = r.directory(c)
	}
	if err != nil {
		return nil, err
	}
	var out []map[string]any
	for _, obj := range docs {
		kind, _ := obj["kind"].(string)
		if items, ok := obj["items"].([]any); ok && strings.HasSuffix(kind, "List") {
			for _, v := range items {
				item, ok := v.(map[string]any)
				if !ok {
					return nil, errors.New("invalid Kubernetes List item")
				}
				out = append(out, item)
			}
		} else if kind != "" && obj["apiVersion"] != nil {
			out = append(out, obj)
		}
	}
	for _, obj := range out {
		if r.settings.AppLabelKey == "" || r.instance == "" {
			continue
		}
		ref := manifestRef(obj)
		if ref.Group == "apiextensions.k8s.io" && ref.Kind == "CustomResourceDefinition" {
			continue
		}
		if ref.Namespace == "" {
			ref.Namespace = r.namespace
		}
		if r.settings.TrackingMethod != "label" {
			a, err := appSubobject(obj, "metadata", "annotations")
			if err != nil {
				return nil, err
			}
			a["argocd.argoproj.io/tracking-id"] = fmt.Sprintf("%s:%s/%s:%s/%s", r.instance, ref.Group, ref.Kind, ref.Namespace, ref.Name)
			delete(a, "argocd.argoproj.io/installation-id")
		}
		if r.settings.TrackingMethod == "label" || r.settings.TrackingMethod == "annotation+label" {
			labels, err := appSubobject(obj, "metadata", "labels")
			if err != nil {
				return nil, err
			}
			label := r.instance
			if r.settings.TrackingMethod == "annotation+label" && len(label) > 63 {
				label = strings.TrimRight(label[:63], ".-_")
			}
			labels[r.settings.AppLabelKey] = label
		}
	}
	return out, nil
}
func manifestRef(obj map[string]any) resourceRef {
	meta, _ := obj["metadata"].(map[string]any)
	kind, _ := obj["kind"].(string)
	ns, _ := meta["namespace"].(string)
	name, _ := meta["name"].(string)
	api, _ := obj["apiVersion"].(string)
	group, version, ok := strings.Cut(api, "/")
	if !ok {
		version, group = group, ""
	}
	return resourceRef{Group: group, Version: version, Kind: kind, Namespace: ns, Name: name}
}

func (r localAppRenderer) directory(c *cobra.Command) ([]map[string]any, error) {
	d := r.source.Directory
	if d == nil {
		d = &appDirectorySource{}
	}
	compile := func(pattern string) (glob.Glob, error) {
		if pattern == "" {
			return nil, nil
		}
		return glob.Compile(pattern)
	}
	include, err := compile(d.Include)
	if err != nil {
		return nil, err
	}
	exclude, err := compile(d.Exclude)
	if err != nil {
		return nil, err
	}
	var docs []map[string]any
	err = fs.WalkDir(r.root.FS(), filepath.ToSlash(r.dir), func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := c.Context().Err(); err != nil {
			return err
		}
		if entry.IsDir() {
			if name != filepath.ToSlash(r.dir) && !d.Recurse {
				return fs.SkipDir
			}
			return nil
		}
		ext := path.Ext(name)
		if ext != ".yaml" && ext != ".yml" && ext != ".json" && ext != ".jsonnet" {
			return nil
		}
		rel := strings.TrimPrefix(name, filepath.ToSlash(r.dir)+"/")
		if include != nil && !include.Match(rel) || exclude != nil && exclude.Match(rel) {
			return nil
		}
		info, err := r.root.Stat(name)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) && entry.Type()&fs.ModeSymlink != 0 {
				return nil
			}
			return err
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		data, err := r.root.ReadFile(name)
		if err != nil {
			return err
		}
		if ext == ".jsonnet" {
			objects, err := r.jsonnet(name, data, d)
			if err != nil {
				return err
			}
			docs = append(docs, objects...)
			return nil
		}
		if bytes.Contains(data, []byte("+argocd:skip-file-rendering")) && ext != ".json" {
			return nil
		}
		objects, err := nativeManifestDocuments(data)
		if err != nil {
			if ext != ".json" && !(bytes.Contains(data, []byte("apiVersion:")) && bytes.Contains(data, []byte("kind:")) && bytes.Contains(data, []byte("metadata:"))) {
				return nil
			}
			return fmt.Errorf("invalid local manifest %s: %w", name, err)
		}
		docs = append(docs, objects...)
		return nil
	})
	return docs, err
}

type localJsonnetImports struct {
	root  *os.Root
	libs  []string
	cache map[string]jsonnet.Contents
}

func (i *localJsonnetImports) Import(from, name string) (jsonnet.Contents, string, error) {
	if filepath.IsAbs(name) {
		return jsonnet.Contents{}, "", errors.New("absolute Jsonnet imports are unsupported")
	}
	for _, dir := range append([]string{filepath.Dir(from)}, i.libs...) {
		file := filepath.Join(dir, name)
		if !filepath.IsLocal(file) {
			return jsonnet.Contents{}, "", errors.New("Jsonnet import outside repository")
		}
		if v, ok := i.cache[file]; ok {
			return v, file, nil
		}
		data, err := i.root.ReadFile(file)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return jsonnet.Contents{}, "", err
		}
		v := jsonnet.MakeContentsRaw(data)
		i.cache[file] = v
		return v, file, nil
	}
	return jsonnet.Contents{}, "", fmt.Errorf("Jsonnet import not found: %s", name)
}
func (r localAppRenderer) jsonnet(name string, data []byte, d *appDirectorySource) ([]map[string]any, error) {
	vm := jsonnet.MakeVM()
	libs := []string{r.dir}
	for _, lib := range d.Jsonnet.Libs {
		p := filepath.Clean(strings.TrimLeft(lib, "/"))
		if !filepath.IsLocal(p) {
			return nil, errors.New("Jsonnet library outside repository")
		}
		libs = append(libs, p)
	}
	vm.Importer(&localJsonnetImports{r.root, libs, map[string]jsonnet.Contents{}})
	for _, v := range d.Jsonnet.TLAs {
		if v.Code {
			vm.TLACode(v.Name, r.expand(v.Value))
		} else {
			vm.TLAVar(v.Name, r.expand(v.Value))
		}
	}
	for _, v := range d.Jsonnet.ExtVars {
		if v.Code {
			vm.ExtCode(v.Name, r.expand(v.Value))
		} else {
			vm.ExtVar(v.Name, r.expand(v.Value))
		}
	}
	out, err := vm.EvaluateAnonymousSnippet(name, string(data))
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(strings.NewReader(out))
	dec.UseNumber()
	if strings.HasPrefix(strings.TrimSpace(out), "[") {
		var objects []map[string]any
		err = dec.Decode(&objects)
		return objects, err
	}
	var obj map[string]any
	err = dec.Decode(&obj)
	return []map[string]any{obj}, err
}
