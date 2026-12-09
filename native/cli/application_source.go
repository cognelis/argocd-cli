package commands

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
	"sigs.k8s.io/yaml"
)

// Only traverse fields touched by the command. Existing manifests can include fields
// from a newer server and must retain them when a single source is edited.
func appSubobject(obj map[string]any, keys ...string) (map[string]any, error) {
	for _, key := range keys {
		child, ok := obj[key].(map[string]any)
		if !ok {
			if obj[key] != nil {
				return nil, fmt.Errorf("invalid application field %s", key)
			}
			child = map[string]any{}
			obj[key] = child
		}
		obj = child
	}
	return obj, nil
}

var appSourceFields = map[string]string{
	"repo": "repoURL", "path": "path", "helm-chart": "chart", "revision": "targetRevision", "tag-prefix": "tagPrefix", "ref": "ref", "source-name": "name",
	"directory-recurse": "directory.recurse", "directory-exclude": "directory.exclude", "directory-include": "directory.include",
	"values": "helm.valueFiles", "ignore-missing-value-files": "helm.ignoreMissingValueFiles", "release-name": "helm.releaseName", "helm-version": "helm.version",
	"helm-pass-credentials": "helm.passCredentials", "helm-skip-crds": "helm.skipCrds", "helm-skip-schema-validation": "helm.skipSchemaValidation",
	"helm-skip-tests": "helm.skipTests", "helm-namespace": "helm.namespace", "helm-kube-version": "helm.kubeVersion", "helm-api-versions": "helm.apiVersions",
	"nameprefix": "kustomize.namePrefix", "namesuffix": "kustomize.nameSuffix", "kustomize-version": "kustomize.version", "kustomize-namespace": "kustomize.namespace",
	"kustomize-kube-version": "kustomize.kubeVersion", "kustomize-api-versions": "kustomize.apiVersions", "kustomize-label-without-selector": "kustomize.labelWithoutSelector",
	"kustomize-label-include-templates": "kustomize.labelIncludeTemplates", "kustomize-force-common-label": "kustomize.forceCommonLabels",
	"kustomize-force-common-annotation": "kustomize.forceCommonAnnotations", "ignore-missing-components": "kustomize.ignoreMissingComponents",
}

func applyAppFields(c *cobra.Command, obj map[string]any, fields map[string]string) (bool, error) {
	changed := false
	f := c.Flags()
	for flag, path := range fields {
		if !f.Changed(flag) {
			continue
		}
		keys := strings.Split(path, ".")
		parent, err := appSubobject(obj, keys[:len(keys)-1]...)
		if err != nil {
			return false, err
		}
		var v any
		switch f.Lookup(flag).Value.Type() {
		case "bool":
			v, err = f.GetBool(flag)
		case "stringArray":
			v, err = f.GetStringArray(flag)
		case "int":
			v, err = f.GetInt(flag)
		default:
			v, err = f.GetString(flag)
		}
		if err != nil {
			return false, err
		}
		parent[keys[len(keys)-1]] = v
		changed = true
	}
	return changed, nil
}

var nativeHelmComma = regexp.MustCompile(`([^\\]),`)

func setSourceOptions(c *cobra.Command, src map[string]any, sourceType string) (bool, error) {
	f := c.Flags()
	changed, err := applyAppFields(c, src, appSourceFields)
	if err != nil {
		return false, err
	}
	if f.Changed("config-management-plugin") {
		name, _ := f.GetString("config-management-plugin")
		plugin, err := appSubobject(src, "plugin")
		if err != nil {
			return false, err
		}
		plugin["name"] = name
		changed = true
	}
	if f.Changed("values-literal-file") {
		path, _ := f.GetString("values-literal-file")
		data, err := readManifestBytes(c, path)
		if err != nil {
			return false, err
		}
		helm, err := appSubobject(src, "helm")
		if err != nil {
			return false, err
		}
		delete(helm, "values")
		delete(helm, "valuesObject")
		if len(data) > 0 {
			raw, err := yaml.YAMLToJSON(data)
			if err != nil {
				return false, errors.New("invalid Helm values")
			}
			var value any
			d := json.NewDecoder(bytes.NewReader(raw))
			d.UseNumber()
			if d.Decode(&value) != nil {
				return false, errors.New("invalid Helm values")
			}
			switch value.(type) {
			case map[string]any, string:
				helm["valuesObject"] = value
			default:
				return false, errors.New("Helm values must contain an object or a string")
			}
		}
		changed = true
	}
	for _, flag := range []string{"kustomize-common-label", "kustomize-common-annotation"} {
		if !f.Changed(flag) {
			continue
		}
		values, _ := f.GetStringArray(flag)
		group, err := appSubobject(src, "kustomize")
		if err != nil {
			return false, err
		}
		pairs := map[string]any{}
		if err := mergeAppPairs(pairs, values, false); err != nil {
			return false, err
		}
		key := "commonLabels"
		if flag == "kustomize-common-annotation" {
			key = "commonAnnotations"
		}
		group[key] = pairs
		changed = true
	}
	for _, field := range []struct{ flag, path string }{
		{"jsonnet-ext-var-code", "directory.jsonnet.extVars"}, {"jsonnet-ext-var-str", "directory.jsonnet.extVars"},
		{"jsonnet-tla-code", "directory.jsonnet.tlas"}, {"jsonnet-tla-str", "directory.jsonnet.tlas"}, {"jsonnet-libs", "directory.jsonnet.libs"},
		{"helm-set", "helm.parameters"}, {"helm-set-string", "helm.parameters"}, {"helm-set-file", "helm.fileParameters"},
		{"kustomize-image", "kustomize.images"}, {"kustomize-replica", "kustomize.replicas"}, {"plugin-env", "plugin.env"}, {"parameter", "helm.parameters"},
	} {
		if !f.Changed(field.flag) {
			continue
		}
		if field.flag == "parameter" && (src["plugin"] != nil || src["kustomize"] != nil || src["directory"] != nil || src["helm"] == nil && sourceType != "" && sourceType != "Helm") {
			return false, errors.New("parameters can only be set on a Helm source")
		}
		path := strings.Split(field.path, ".")
		parent, err := appSubobject(src, path[:len(path)-1]...)
		if err != nil {
			return false, err
		}
		key := path[len(path)-1]
		items, err := ruleEntries(parent, key)
		if err != nil {
			return false, err
		}
		values, _ := f.GetStringArray(field.flag)
		for _, v := range values {
			name, value, pair := strings.Cut(v, "=")
			var entry any
			var index = -1
			switch field.flag {
			case "jsonnet-libs":
				entry = v
			case "jsonnet-tla-code", "jsonnet-tla-str", "jsonnet-ext-var-code", "jsonnet-ext-var-str":
				entry = map[string]any{"name": name, "value": value, "code": strings.HasSuffix(field.flag, "-code")}
			case "kustomize-image":
				entry = v
				index = slices.IndexFunc(items, func(item any) bool { image, ok := item.(string); return ok && sameKustomizeImage(v, image) })
			default:
				if !pair || name == "" {
					return false, fmt.Errorf("--%s expects name=value", field.flag)
				}
				row := map[string]any{"name": name}
				switch field.flag {
				case "kustomize-replica":
					if count, err := strconv.ParseInt(value, 10, 32); err == nil {
						row["count"] = count
					} else {
						row["count"] = value
					}
				case "plugin-env":
					row["value"] = value
				case "helm-set-file":
					row["path"] = nativeHelmComma.ReplaceAllString(value, `$1\,`)
				default:
					row["value"] = nativeHelmComma.ReplaceAllString(value, `$1\,`)
					if field.flag == "helm-set-string" {
						row["forceString"] = true
					}
				}
				entry = row
				index = slices.IndexFunc(items, func(item any) bool { e, _ := item.(map[string]any); return e["name"] == name })
			}
			if index < 0 {
				items = append(items, entry)
			} else {
				items[index] = entry
			}
		}
		parent[key] = items
		changed = true
	}
	return changed, nil
}

func mergeAppPairs(dest map[string]any, values []string, allowEmpty bool) error {
	for _, v := range values {
		key, val, ok := strings.Cut(v, "=")
		if key == "" || !ok && !allowEmpty {
			return errors.New("expected a key=value pair")
		}
		dest[key] = val
	}
	return nil
}
