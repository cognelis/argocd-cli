package commands

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"
)

const applicationService = "/application.ApplicationService/"

type resourceRef struct{ Group, Version, Kind, Namespace, Name string }

func nativeResourceCommands() []nativeAction {
	get := &cobra.Command{Use: "get-resource APPNAME", Short: "Get live resource manifests", Args: cobra.ExactArgs(1)}
	patch := &cobra.Command{Use: "patch-resource APPNAME", Short: "Patch matching live resources", Args: cobra.ExactArgs(1)}
	del := &cobra.Command{Use: "delete-resource APPNAME", Short: "Delete matching live resources", Args: cobra.ExactArgs(1)}
	for _, cmd := range []*cobra.Command{get, patch, del} {
		f := cmd.Flags()
		f.StringP("app-namespace", "N", "", "Namespace of the application")
		f.String("resource-name", "", "Name of the resource")
		f.String("kind", "", "Kind of resource")
		cmd.MarkFlagRequired("kind")
		f.String("group", "", "API group of the resource")
		f.String("project", "", "Application project")
	}
	get.Flags().StringSlice("filter-fields", nil, "Comma-separated field paths to include")
	get.Flags().Bool("show-managed-fields", false, "Include metadata.managedFields")
	get.Flags().StringP("output", "o", "wide", "Output format (wide, yaml, json)")
	for _, cmd := range []*cobra.Command{patch, del} {
		cmd.Flags().String("namespace", "", "Namespace of the resource")
		cmd.Flags().Bool("all", false, "Apply to every matching resource")
	}
	patch.Flags().String("patch", "", "Patch body")
	patch.MarkFlagRequired("patch")
	patch.Flags().String("patch-type", "application/merge-patch+json", "Patch media type")
	del.Flags().Bool("force", false, "Force deletion")
	del.Flags().Bool("orphan", false, "Orphan dependents")
	return []nativeAction{{get, getAppResource}, {patch, mutateAppResource}, {del, mutateAppResource}}
}

func (r resourceRef) matches(c *cobra.Command, mutating bool) bool {
	f := c.Flags()
	group, _ := f.GetString("group")
	kind, _ := f.GetString("kind")
	name, _ := f.GetString("resource-name")
	namespace, _ := f.GetString("namespace")
	return (name == "" || name == r.Name) && (kind == r.Kind || kind == "" && c.Name() == "list") && (namespace == "" || namespace == r.Namespace) &&
		(group == r.Group || group == "" && (!mutating || !f.Changed("group")))
}

func (r resourceRef) request(c *cobra.Command, app map[string]string) map[string]any {
	req := map[string]any{"name": app["name"], "appNamespace": app["appNamespace"],
		"group": r.Group, "version": r.Version, "kind": r.Kind, "namespace": r.Namespace, "resourceName": r.Name}
	if c.Flags().Lookup("project") != nil {
		req["project"], _ = c.Flags().GetString("project")
	}
	return req
}

func managedResourceRefs(c *cobra.Command, app map[string]string, p *profileAPI, includeApp, all bool) ([]resourceRef, error) {
	var resources struct{ Items []struct{ LiveState string } }
	if err := p.client.Invoke(c.Context(), applicationService+"ManagedResources", p.token, map[string]string{"applicationName": app["name"], "appNamespace": app["appNamespace"]}, &resources); err != nil {
		return nil, err
	}
	refs := []resourceRef{}
	for _, resource := range resources.Items {
		if resource.LiveState == "" || resource.LiveState == "null" {
			continue
		}
		var obj struct {
			APIVersion, Kind string
			Metadata         struct{ Name, Namespace string }
		}
		if err := json.Unmarshal([]byte(resource.LiveState), &obj); err != nil {
			return nil, err
		}
		group, version, ok := strings.Cut(obj.APIVersion, "/")
		if !ok {
			group, version = "", group
		}
		r := resourceRef{group, version, obj.Kind, obj.Metadata.Namespace, obj.Metadata.Name}
		if r.matches(c, true) {
			refs = append(refs, r)
		}
	}
	if includeApp {
		var obj struct {
			Metadata struct{ Name, Namespace string }
		}
		if err := p.client.Invoke(c.Context(), applicationService+"Get", p.token, app, &obj); err != nil {
			return nil, err
		}
		r := resourceRef{"argoproj.io", "v1alpha1", "Application", obj.Metadata.Namespace, obj.Metadata.Name}
		if r.matches(c, true) {
			refs = append(refs, r)
		}
	}
	if len(refs) == 0 {
		return nil, errors.New("no matching resource found")
	}
	if len(refs) > 1 && !all {
		return nil, errors.New("multiple resources match inputs, use the --all flag to select multiple resources")
	}
	return refs, nil
}

func mutateAppResource(c *cobra.Command, args []string, p *profileAPI) error {
	app := applicationQuery(c, args[0])
	all, _ := c.Flags().GetBool("all")
	refs, err := managedResourceRefs(c, app, p, false, all)
	if err != nil {
		return err
	}
	for _, r := range refs {
		req := r.request(c, app)
		if c.Name() == "patch-resource" {
			req["patch"], _ = c.Flags().GetString("patch")
			req["patchType"], _ = c.Flags().GetString("patch-type")
			if err := p.client.Invoke(c.Context(), applicationService+"PatchResource", p.token, req, nil); err != nil {
				return err
			}
			printResourceChange(c, r.Name, "patched")
		} else {
			target := fmt.Sprintf("%s/%s %s/%s", r.Group, r.Kind, r.Namespace, r.Name)
			ok, err := confirmAction(c, "Are you sure you want to delete "+target+" ? [y/n]")
			if err != nil {
				return err
			}
			if !ok {
				fmt.Fprintf(c.OutOrStdout(), "The command to delete %s was cancelled.\n", target)
				continue
			}
			req["force"], _ = c.Flags().GetBool("force")
			req["orphan"], _ = c.Flags().GetBool("orphan")
			if err := p.client.Invoke(c.Context(), applicationService+"DeleteResource", p.token, req, nil); err != nil {
				return err
			}
			printResourceChange(c, r.Name, "deleted")
		}
	}
	return nil
}

func printResourceChange(c *cobra.Command, name, change string) {
	level, _ := c.Flags().GetString("loglevel")
	switch strings.ToLower(level) {
	case "", "info", "debug", "trace":
		fmt.Fprintf(c.ErrOrStderr(), "Resource '%s' %s\n", name, change)
	}
}

func getAppResource(c *cobra.Command, args []string, p *profileAPI) error {
	f := c.Flags()
	app := applicationQuery(c, args[0])
	var tree struct{ Nodes []resourceRef }
	if err := p.client.Invoke(c.Context(), applicationService+"ResourceTree", p.token, map[string]string{"applicationName": app["name"], "appNamespace": app["appNamespace"]}, &tree); err != nil {
		return err
	}
	showManaged, _ := f.GetBool("show-managed-fields")
	fields, _ := f.GetStringSlice("filter-fields")
	output, _ := f.GetString("output")
	target, _ := f.GetString("resource-name")
	objects := []map[string]any{}
	for _, r := range tree.Nodes {
		if !r.matches(c, false) {
			continue
		}
		var response struct{ Manifest string }
		if err := p.client.Invoke(c.Context(), applicationService+"GetResource", p.token, r.request(c, app), &response); err != nil {
			return err
		}
		var obj map[string]any
		dec := json.NewDecoder(strings.NewReader(response.Manifest))
		dec.UseNumber()
		if err := dec.Decode(&obj); err != nil {
			return err
		}
		if obj == nil {
			return errors.New("server returned an empty manifest")
		}
		metadata, _ := obj["metadata"].(map[string]any)
		if !showManaged {
			delete(metadata, "managedFields")
		}
		if len(fields) > 0 {
			obj = projectResourceFields(obj, append(slices.Clone(fields), "metadata.name")).(map[string]any)
		}
		objects = append(objects, obj)
	}
	if output == "json" || output == "yaml" {
		for i, obj := range objects {
			if i != 0 {
				fmt.Fprintln(c.OutOrStdout(), "---")
			}
			if err := writeNativeObject(c, obj, output); err != nil {
				return err
			}
		}
		return nil
	}
	w := tabwriter.NewWriter(c.OutOrStdout(), 0, 0, 2, ' ', 0)
	if target == "" {
		fmt.Fprintln(w, "FIELD\tRESOURCE NAME\tVALUE")
	} else {
		fmt.Fprintln(w, "FIELD\tVALUE")
	}
	for _, obj := range objects {
		metadata, _ := obj["metadata"].(map[string]any)
		name, _ := metadata["name"].(string)
		if len(fields) > 0 {
			delete(metadata, "name")
		}
		writeResourceTable(w, obj, "", name, target == "")
	}
	return w.Flush()
}

func projectResourceFields(value any, paths []string) any {
	switch v := value.(type) {
	case []any:
		list := make([]any, 0, len(v))
		for _, item := range v {
			if obj, ok := projectResourceFields(item, paths).(map[string]any); ok && len(obj) != 0 {
				list = append(list, obj)
			}
		}
		return list
	case map[string]any:
		result := map[string]any{}
		sub := map[string][]string{}
		for _, path := range paths {
			key, rest, nested := strings.Cut(path, ".")
			if item, ok := v[key]; ok {
				if nested {
					sub[key] = append(sub[key], rest)
				} else {
					result[key] = item
				}
			}
		}
		for key, inner := range sub {
			if _, whole := result[key]; !whole {
				if obj := projectResourceFields(v[key], inner); obj != nil {
					result[key] = obj
				}
			}
		}
		return result
	default:
		return nil
	}
}

func writeResourceTable(w io.Writer, value any, path, name string, showName bool) {
	switch v := value.(type) {
	case map[string]any:
		for _, key := range slices.Sorted(maps.Keys(v)) {
			next := key
			if path != "" {
				next = path + "." + key
			}
			writeResourceTable(w, v[key], next, name, showName)
		}
	case []any:
		for i, item := range v {
			writeResourceTable(w, item, fmt.Sprintf("%s[%d]", path, i), name, showName)
		}
	default:
		if showName {
			fmt.Fprintf(w, "%s\t%s\t%v\n", path, name, v)
		} else {
			fmt.Fprintf(w, "%s\t%v\n", path, v)
		}
	}
}
