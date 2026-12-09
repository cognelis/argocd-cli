package commands

import (
	"errors"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"

	"connectrpc.com/connect"
	"github.com/spf13/cobra"
)

func addNativeCreateFlags(c *cobra.Command) {
	f := c.Flags()
	f.String("name", "", "Application name")
	f.StringP("file", "f", "", "Manifest path, URL or - for stdin")
	f.StringArrayP("label", "l", nil, "Application label key=value")
	f.StringArray("annotations", nil, "Application annotation key=value")
	f.Bool("set-finalizer", false, "Cascade resource deletion with the application")
	_ = f.SetAnnotation("file", cobra.BashCompFilenameExt, []string{"json", "yaml", "yml"})
}

func nativeAppDocuments(c *cobra.Command, args []string, original []byte) ([]map[string]any, error) {
	f := c.Flags()
	path, _ := f.GetString("file")
	name, _ := f.GetString("name")
	ns, _ := f.GetString("app-namespace")
	labels, _ := f.GetStringArray("label")
	annotations, _ := f.GetStringArray("annotations")
	finalize, _ := f.GetBool("set-finalizer")
	var docs []map[string]any
	var err error
	if path != "" {
		data := original
		if data == nil {
			data, err = readManifestBytes(c, path)
		}
		if err != nil {
			return nil, err
		}
		docs, err = nativeManifestDocuments(data)
		if err != nil {
			return nil, err
		}
		if len(docs) == 0 {
			return nil, errors.New("no applications in manifest")
		}
	} else {
		if len(args) > 0 {
			if name != "" && name != args[0] {
				return nil, errors.New("--name and application name differ")
			}
			name = args[0]
		}
		short, namespace := qualifiedResource(name, "")
		meta := map[string]any{"name": short}
		if namespace != "" {
			meta["namespace"] = namespace
		}
		docs = []map[string]any{{"metadata": meta, "spec": map[string]any{}}}
	}
	for _, obj := range docs {
		if kind := obj["kind"]; kind != nil && kind != "Application" {
			return nil, errors.New("expected an Application manifest")
		}
		if group := obj["apiVersion"]; group != nil && group != "argoproj.io/v1alpha1" {
			return nil, errors.New("expected an argoproj.io/v1alpha1 Application")
		}
		obj["kind"], obj["apiVersion"] = "Application", "argoproj.io/v1alpha1"
		meta, err := appSubobject(obj, "metadata")
		if err != nil {
			return nil, err
		}
		if path != "" && path != "-" {
			if len(args) == 1 && args[0] != meta["name"] {
				return nil, errors.New("application name differs from manifest metadata.name")
			}
			if name != "" {
				meta["name"] = name
			}
		}
		if id, _ := meta["name"].(string); id == "" {
			return nil, errors.New("application name is required")
		}
		if ns != "" {
			meta["namespace"] = ns
		}
		if finalize {
			entries, err := ruleEntries(meta, "finalizers")
			if err != nil {
				return nil, err
			}
			const resourceFinalizer = "resources-finalizer.argocd.argoproj.io"
			if !slices.Contains(entries, any(resourceFinalizer)) {
				meta["finalizers"] = append(entries, resourceFinalizer)
			}
		}
		if path == "-" {
			continue
		}
		for _, pair := range []struct {
			key    string
			values []string
		}{{"labels", labels}, {"annotations", annotations}} {
			if len(pair.values) == 0 {
				continue
			}
			dest, err := appSubobject(meta, pair.key)
			if err != nil {
				return nil, err
			}
			if err := mergeAppPairs(dest, pair.values, pair.key == "annotations"); err != nil {
				return nil, err
			}
		}
		spec, err := appSubobject(obj, "spec")
		if err != nil {
			return nil, err
		}
		sources, err := ruleEntries(spec, "sources")
		if err != nil {
			return nil, err
		}
		if len(sources) == 0 {
			src, err := appSubobject(spec, "source")
			if err != nil {
				return nil, err
			}
			if _, err := applyNativeAppSpec(c, spec, src, ""); err != nil {
				return nil, err
			}
			if len(src) == 0 && spec["sourceHydrator"] != nil {
				delete(spec, "source")
			}
		}
	}
	return docs, nil
}

func createNativeApps(c *cobra.Command, args []string, p *profileAPI) error {
	docs, err := nativeAppDocuments(c, args, nil)
	if err != nil {
		return err
	}
	f := c.Flags()
	upsert, _ := f.GetBool("upsert")
	validate, _ := f.GetBool("validate")
	for _, obj := range docs {
		meta := obj["metadata"].(map[string]any)
		name := meta["name"].(string)
		ns, _ := meta["namespace"].(string)
		q := map[string]string{"name": name, "appNamespace": ns}
		var existing, created map[string]any
		if err := p.client.Invoke(c.Context(), applicationService+"Get", p.token, q, &existing); err != nil {
			if !hasAPIStatus(err, connect.CodeNotFound, 404) && !hasAPIStatus(err, connect.CodePermissionDenied, 403) {
				return err
			}
			existing = nil
		}
		req := map[string]any{"application": obj, "validate": validate, "upsert": upsert}
		if err := p.client.Invoke(c.Context(), applicationService+"Create", p.token, req, &created); err != nil {
			return err
		}
		action := "created"
		if existing != nil {
			action = "unchanged"
			if upsert && appSpecChanged(existing, created) {
				action = "updated"
			}
		}
		if _, err := fmt.Fprintf(c.OutOrStdout(), "application '%s' %s\n", name, action); err != nil {
			return err
		}
	}
	return nil
}

func appSpecChanged(old, current map[string]any) bool {
	spec, _ := old["spec"].(map[string]any)
	if spec != nil && (spec["project"] == nil || spec["project"] == "") {
		spec["project"] = "default"
	}
	if !reflect.DeepEqual(spec, current["spec"]) {
		return true
	}
	a, _ := old["metadata"].(map[string]any)
	b, _ := current["metadata"].(map[string]any)
	for _, key := range []string{"labels", "annotations", "finalizers"} {
		if !reflect.DeepEqual(a[key], b[key]) {
			return true
		}
	}
	return false
}

func addAdminAppSpec(root *cobra.Command) {
	parent := nativeGroup(root, "admin app")
	c := &cobra.Command{Use: "generate-spec APPNAME", Short: "Generate a declarative application manifest", Args: cobra.MaximumNArgs(1), Annotations: map[string]string{"product": "true"}}
	addNativeCreateFlags(c)
	addNativeAppSpecFlags(c)
	c.Flags().StringP("output", "o", "yaml", "Output format (yaml or json)")
	c.Flags().BoolP("inline", "i", false, "Update the input file and keep a .back copy")
	c.RunE = func(c *cobra.Command, args []string) error {
		file, _ := c.Flags().GetString("file")
		inline, _ := c.Flags().GetBool("inline")
		var original []byte
		if inline {
			if file == "" || file == "-" || strings.Contains(file, "://") {
				return errors.New("--inline requires a local --file")
			}
			var err error
			original, err = os.ReadFile(file)
			if err != nil {
				return err
			}
		}
		docs, err := nativeAppDocuments(c, args, original)
		if err != nil {
			return err
		}
		if len(docs) != 1 {
			return errors.New("generate-spec requires exactly one application")
		}
		cleanGeneratedManifest(docs[0])
		return writeGeneratedSpec(c, docs[0], file, original)
	}
	if old, _, _ := parent.Find([]string{c.Name()}); old != parent {
		parent.RemoveCommand(old)
	}
	parent.AddCommand(c)
}
