package commands

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/spf13/cobra"
)

func sourceIndex(c *cobra.Command, sources []any) (int, error) {
	pos, _ := c.Flags().GetInt("source-position")
	name, _ := c.Flags().GetString("source-name")
	if name != "" {
		if pos != -1 {
			return 0, errors.New("choose one of --source-name and --source-position")
		}
		pos = slices.IndexFunc(sources, func(v any) bool { src, _ := v.(map[string]any); return src["name"] == name }) + 1
	}
	if pos <= 0 || pos > len(sources) {
		return 0, errors.New("select a valid source name or position")
	}
	return pos - 1, nil
}

var unsetSourceFields = []struct {
	flag, group, key string
	list             bool
}{
	{"ref", "", "ref", false},
	{"nameprefix", "kustomize", "namePrefix", false}, {"namesuffix", "kustomize", "nameSuffix", false},
	{"kustomize-version", "kustomize", "version", false}, {"kustomize-namespace", "kustomize", "namespace", false},
	{"ignore-missing-components", "kustomize", "ignoreMissingComponents", false},
	{"kustomize-image", "kustomize", "images", true}, {"kustomize-replica", "kustomize", "replicas", true},
	{"parameter", "helm", "parameters", true}, {"values", "helm", "valueFiles", true},
	{"values-literal", "helm", "values", false}, {"ignore-missing-value-files", "helm", "ignoreMissingValueFiles", false}, {"pass-credentials", "helm", "passCredentials", false},
	{"plugin-env", "plugin", "env", true},
}

func nativeUnsetSource() nativeAction {
	c := &cobra.Command{Use: "unset APPNAME", Short: "Remove overrides from an application source", Args: cobra.ExactArgs(1)}
	for _, f := range unsetSourceFields {
		if f.list {
			short := ""
			if f.flag == "parameter" {
				short = "p"
			}
			c.Flags().StringArrayP(f.flag, short, nil, "Remove entries from "+f.key)
		} else {
			c.Flags().Bool(f.flag, false, "Remove the "+f.key+" override")
		}
	}
	c.Flags().Int("source-position", -1, "One-based source position")
	c.Flags().String("source-name", "", "Name of the source")
	c.Flags().StringP("app-namespace", "N", "", "Namespace of the application")
	return nativeAction{c, func(c *cobra.Command, args []string, p *profileAPI) error {
		q := applicationQuery(c, args[0])
		obj, err := loadNativeApp(c, p, q)
		if err != nil {
			return err
		}
		spec := obj["spec"].(map[string]any)
		src, _ := spec["source"].(map[string]any)
		if sources, _ := spec["sources"].([]any); len(sources) > 0 {
			i, err := sourceIndex(c, sources)
			if err != nil {
				return err
			}
			src, _ = sources[i].(map[string]any)
		} else if name, _ := c.Flags().GetString("source-name"); name != "" && src["name"] != name {
			return errors.New("select a valid source name")
		}
		if src == nil {
			return errors.New("application has no source")
		}
		changed, err := unsetSourceOverrides(c, src)
		if err != nil || !changed {
			return err
		}
		yes, err := confirmAction(c, "Are you sure you want to unset the parameters? [y/n] ")
		if err != nil {
			return err
		}
		if !yes {
			fmt.Fprintln(c.OutOrStdout(), "The command to unset the parameters has been cancelled.")
			return nil
		}
		return p.client.Invoke(c.Context(), applicationService+"UpdateSpec", p.token, map[string]any{"name": q["name"], "appNamespace": q["appNamespace"], "spec": spec, "validate": false}, nil)
	}}
}

func unsetSourceOverrides(c *cobra.Command, src map[string]any) (bool, error) {
	changed, applicable := false, false
	for _, f := range unsetSourceFields {
		if !c.Flags().Changed(f.flag) {
			continue
		}
		obj := src
		if f.group != "" {
			obj, _ = src[f.group].(map[string]any)
			if obj == nil {
				continue
			}
		}
		if !f.list {
			remove, _ := c.Flags().GetBool(f.flag)
			if !remove {
				continue
			}
			applicable = true
			if _, ok := obj[f.key]; ok {
				delete(obj, f.key)
				changed = true
			}
			if f.flag == "values-literal" && obj["valuesObject"] != nil {
				delete(obj, "valuesObject")
				changed = true
			}
			continue
		}
		applicable = true
		names, _ := c.Flags().GetStringArray(f.flag)
		items, _ := obj[f.key].([]any)
		remaining := slices.DeleteFunc(items, func(item any) bool {
			value, ok := item.(string)
			if !ok {
				entry, _ := item.(map[string]any)
				value, _ = entry["name"].(string)
			}
			if f.key == "images" {
				return slices.ContainsFunc(names, func(name string) bool { return sameKustomizeImage(name, value) })
			}
			return slices.Contains(names, value)
		})
		if len(remaining) != len(items) {
			obj[f.key] = remaining
			changed = true
		}
	}
	if !applicable {
		return false, errors.New("select an override to unset on this source")
	}
	return changed, nil
}

func sameKustomizeImage(name, image string) bool {
	for _, sep := range []string{"=", ":", "@"} {
		if left, _, ok := strings.Cut(image, sep); ok {
			other, _, _ := strings.Cut(name, sep)
			return left == other
		}
	}
	return name == image
}
