package commands

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"

	"github.com/spf13/cobra"
	"sigs.k8s.io/yaml"
)

const projectService = "/project.ProjectService/"

var projectRestrictions = []struct {
	flag, field string
	cluster     bool
}{
	{"allow-cluster-resource", "clusterResourceWhitelist", true}, {"deny-cluster-resource", "clusterResourceBlacklist", true},
	{"allow-namespaced-resource", "namespaceResourceWhitelist", false}, {"deny-namespaced-resource", "namespaceResourceBlacklist", false},
}

func nativeProjects() []nativeAction {
	create := &cobra.Command{Use: "create [PROJECT]", Short: "Create a project", Args: cobra.MaximumNArgs(1)}
	create.Flags().StringP("file", "f", "", "Path or URL to a project manifest, or - for stdin")
	create.Flags().Bool("upsert", false, "Update an existing project")
	set := &cobra.Command{Use: "set PROJECT", Short: "Set project parameters", Args: cobra.ExactArgs(1)}
	addProjectSpecOptions(create)
	addProjectSpecOptions(set)
	remove := &cobra.Command{Use: "delete PROJECT...", Short: "Delete projects", Args: cobra.MinimumNArgs(1)}
	list := &cobra.Command{Use: "list", Short: "List projects", Args: cobra.NoArgs}
	get := &cobra.Command{Use: "get PROJECT", Short: "Get project details", Args: cobra.ExactArgs(1)}
	list.Flags().StringP("output", "o", "wide", "Output format (wide, name, json or yaml)")
	get.Flags().StringP("output", "o", "wide", "Output format (wide, json or yaml)")
	return append([]nativeAction{{create, writeProject}, {set, writeProject}, {remove, deleteProjects}, {list, listNativeProjects}, {get, getNativeProject}, nativeEditCommand(true)}, nativeProjectRules()...)
}

func addProjectSpecOptions(c *cobra.Command) {
	f := c.Flags()
	f.String("description", "", "Project description")
	f.StringArrayP("dest", "d", nil, "Permitted server,namespace")
	f.StringArrayP("src", "s", nil, "Permitted source repository URL")
	f.StringSlice("signature-keys", nil, "GnuPG signing key IDs")
	f.StringSlice("source-namespaces", nil, "Permitted application source namespaces")
	f.StringArray("dest-service-accounts", nil, "Permitted server,namespace,defaultServiceAccount")
	f.Bool("orphaned-resources", false, "Enable orphaned resource monitoring")
	f.Bool("orphaned-resources-warn", false, "Warn when orphaned resources are present")
	for _, r := range projectRestrictions {
		f.StringArray(r.flag, nil, "Resource restriction in group/kind format")
	}
}

func readManifestBytes(c *cobra.Command, path string) ([]byte, error) {
	var data []byte
	var err error
	u, parseErr := url.ParseRequestURI(path)
	switch {
	case path == "-":
		data, err = io.ReadAll(c.InOrStdin())
	case parseErr == nil && (u.Scheme == "https" || u.Scheme == "http"):
		req, err := http.NewRequestWithContext(c.Context(), http.MethodGet, path, nil)
		if err != nil {
			return nil, err
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			return nil, err
		}
		defer res.Body.Close()
		if res.StatusCode/100 != 2 {
			return nil, fmt.Errorf("manifest download returned HTTP %d", res.StatusCode)
		}
		data, err = io.ReadAll(res.Body)
		if err != nil {
			return nil, err
		}
	default:
		data, err = os.ReadFile(path)
	}
	if err != nil {
		return nil, err
	}
	return data, nil
}

func readManifest(c *cobra.Command, path string) (map[string]any, error) {
	data, err := readManifestBytes(c, path)
	if err != nil {
		return nil, err
	}
	return parseManifest(data)
}

func parseManifest(data []byte) (map[string]any, error) {
	b, err := yaml.YAMLToJSON(data)
	if err != nil {
		return nil, errors.New("invalid YAML or JSON manifest")
	}
	var obj map[string]any
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	if err := dec.Decode(&obj); err != nil || obj == nil {
		return nil, errors.New("expected a Kubernetes object")
	}
	return obj, nil
}

func projectSpec(c *cobra.Command, args []string, p *profileAPI, create bool, source []byte) (map[string]any, bool, error) {
	file, _ := c.Flags().GetString("file")
	obj := map[string]any{"apiVersion": "argoproj.io/v1alpha1", "kind": "AppProject"}
	switch {
	case create && file != "":
		var err error
		if source == nil {
			source, err = readManifestBytes(c, file)
			if err != nil {
				return nil, false, err
			}
		}
		obj, err = parseManifest(source)
		if err != nil {
			return nil, false, err
		}
		if obj["apiVersion"] == nil {
			obj["apiVersion"] = "argoproj.io/v1alpha1"
		}
		if obj["kind"] == nil {
			obj["kind"] = "AppProject"
		}
		meta, _ := obj["metadata"].(map[string]any)
		name, _ := meta["name"].(string)
		if name == "" || (len(args) == 1 && name != args[0]) {
			return nil, false, errors.New("project name missing or different from manifest metadata.name")
		}
	case create:
		if len(args) == 0 || args[0] == "" {
			return nil, false, errors.New("a project name or manifest is required")
		}
		obj["metadata"] = map[string]any{"name": args[0]}
	default:
		var err error
		obj, err = loadProjectForUpdate(c, p, args[0])
		if err != nil {
			return nil, false, err
		}
	}
	spec, _ := obj["spec"].(map[string]any)
	if spec == nil {
		spec = make(map[string]any)
		obj["spec"] = spec
	}
	changed, err := setProjectSpec(c, spec)
	if err != nil {
		return nil, false, err
	}
	return obj, changed, nil
}

func writeProject(c *cobra.Command, args []string, p *profileAPI) error {
	create := c.Name() == "create"
	obj, changed, err := projectSpec(c, args, p, create, nil)
	if err != nil {
		return err
	}
	body := map[string]any{"project": obj}
	if create {
		body["upsert"], _ = c.Flags().GetBool("upsert")
		return p.client.Invoke(c.Context(), projectService+"Create", p.token, body, nil)
	}
	if !changed {
		return errors.New("please set at least one option to update")
	}
	return p.client.Invoke(c.Context(), projectService+"Update", p.token, body, nil)
}

func loadProjectForUpdate(c *cobra.Command, p *profileAPI, name string) (map[string]any, error) {
	var obj map[string]any
	if err := p.client.Invoke(c.Context(), projectService+"Get", p.token, map[string]string{"name": name}, &obj); err != nil {
		return nil, err
	}
	meta, _ := obj["metadata"].(map[string]any)
	if meta["name"] != name {
		return nil, errors.New("unexpected project in server response")
	}
	if obj["spec"] == nil {
		obj["spec"] = map[string]any{}
	}
	if _, ok := obj["spec"].(map[string]any); !ok {
		return nil, errors.New("invalid project spec")
	}
	return obj, nil
}

func setProjectSpec(c *cobra.Command, spec map[string]any) (bool, error) {
	f := c.Flags()
	changed := false
	if f.Changed("description") {
		spec["description"], _ = f.GetString("description")
		changed = true
	}
	if f.Changed("src") {
		spec["sourceRepos"], _ = f.GetStringArray("src")
		changed = true
	}
	if f.Changed("source-namespaces") {
		spec["sourceNamespaces"], _ = f.GetStringSlice("source-namespaces")
		changed = true
	}
	if f.Changed("signature-keys") {
		keys, _ := f.GetStringSlice("signature-keys")
		ids := make([]map[string]string, 0, len(keys))
		for _, key := range keys {
			id, err := gpgKeyID(key)
			if err != nil {
				return false, err
			}
			ids = append(ids, map[string]string{"keyID": id})
		}
		spec["signatureKeys"] = ids
		changed = true
	}
	for _, dest := range []struct {
		flag, field string
		keys        []string
	}{
		{"dest", "destinations", []string{"server", "namespace"}}, {"dest-service-accounts", "destinationServiceAccounts", []string{"server", "namespace", "defaultServiceAccount"}},
	} {
		if !f.Changed(dest.flag) {
			continue
		}
		values, _ := f.GetStringArray(dest.flag)
		items := make([]map[string]string, 0, len(values))
		for _, value := range values {
			parts := strings.Split(value, ",")
			if len(parts) != len(dest.keys) {
				return false, fmt.Errorf("--%s expects %s", dest.flag, strings.Join(dest.keys, ","))
			}
			row := make(map[string]string, len(parts))
			for i, key := range dest.keys {
				row[key] = parts[i]
			}
			items = append(items, row)
		}
		spec[dest.field] = items
		changed = true
	}
	for _, r := range projectRestrictions {
		if !f.Changed(r.flag) {
			continue
		}
		raw, _ := f.GetStringArray(r.flag)
		rows := make([]map[string]string, 0, len(raw))
		for _, value := range raw {
			parts := strings.Split(value, "/")
			var row map[string]string
			switch len(parts) {
			case 1:
				row = map[string]string{"kind": parts[0]}
			case 2:
				row = map[string]string{"group": parts[0], "kind": parts[1]}
			case 3:
				if r.cluster {
					row = map[string]string{"group": parts[0], "kind": parts[1], "name": parts[2]}
				}
			}
			if row != nil {
				rows = append(rows, row)
			}
		}
		spec[r.field] = rows
		changed = true
	}
	if f.Changed("orphaned-resources") || f.Changed("orphaned-resources-warn") {
		enabled, _ := f.GetBool("orphaned-resources")
		settings := map[string]any{}
		if f.Changed("orphaned-resources-warn") {
			settings["warn"], _ = f.GetBool("orphaned-resources-warn")
			enabled = true
		}
		if enabled {
			spec["orphanedResources"] = settings
		} else {
			delete(spec, "orphanedResources")
		}
		changed = true
	}
	return changed, nil
}

func deleteProjects(c *cobra.Command, args []string, p *profileAPI) error {
	for _, name := range args {
		yes, err := confirmAction(c, fmt.Sprintf("Are you sure you want to delete %s? [y/n]", name))
		if err != nil {
			return err
		}
		if !yes {
			if _, err := fmt.Fprintf(c.OutOrStdout(), "The command to delete %s was cancelled.\n", name); err != nil {
				return err
			}
			continue
		}
		if err := p.client.Invoke(c.Context(), projectService+"Delete", p.token, map[string]string{"name": name}, nil); err != nil {
			return err
		}
	}
	return nil
}
