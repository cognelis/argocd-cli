package commands

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path"
	"reflect"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/cognelis/argocd-cli/native/customize"
	"github.com/cognelis/argocd-cli/native/health"
	"github.com/spf13/cobra"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/yaml"
)

func (s settingsFiles) resourceOverride(c *cobra.Command, args []string) error {
	raw, err := os.ReadFile(args[0])
	if err != nil {
		return err
	}
	obj, err := parseManifest(raw)
	if err != nil {
		return err
	}
	ref := manifestRef(obj)
	if ref.Kind == "" || obj["apiVersion"] == nil {
		return errors.New("resource needs a kind and apiVersion")
	}
	key := path.Join(ref.Group, ref.Kind)
	rules, compare, err := s.customizations()
	if err != nil {
		return err
	}
	if c.Name() == "health" {
		return overrideHealth(c, obj, key, rules)
	}
	if c.Name() == "list-actions" || c.Name() == "run-action" {
		return overrideAction(c, args, obj, key, rules[key])
	}
	updates := c.Name() == "ignore-resource-updates"
	var rule appIgnoreRule
	for _, name := range slices.Sorted(maps.Keys(rules)) {
		group, kind, ok := strings.Cut(name, "/")
		if !ok {
			kind, group = name, ""
		}
		if !matchesIgnoreRule(appIgnoreRule{Group: group, Kind: kind}, ref) {
			continue
		}
		r := rules[name]
		var inputs []string
		if updates {
			inputs = append(inputs, r.IgnoreResourceUpdates)
		}
		if !updates || compare.IgnoreDifferencesOnResourceUpdates {
			inputs = append(inputs, r.IgnoreDifferences)
		}
		for _, v := range inputs {
			if v == "" {
				continue
			}
			var partial appIgnoreRule
			if err := yaml.Unmarshal([]byte(v), &partial); err != nil {
				return err
			}
			rule.JSONPointers = append(rule.JSONPointers, partial.JSONPointers...)
			rule.JQPathExpressions = append(rule.JQPathExpressions, partial.JQPathExpressions...)
		}
	}
	if !updates || compare.IgnoreDifferencesOnResourceUpdates {
		switch strings.ToLower(compare.IgnoreResourceStatusField) {
		case "none", "false", "off":
		case "crd":
			if key == "apiextensions.k8s.io/CustomResourceDefinition" {
				rule.JSONPointers = append(rule.JSONPointers, "/status")
			}
		default:
			rule.JSONPointers = append(rule.JSONPointers, "/status")
		}
	}
	if updates {
		rule.JSONPointers = append(rule.JSONPointers, "/metadata/resourceVersion", "/metadata/generation", "/metadata/managedFields")
	}
	result, err := ignoreAppFields(c, obj, rule)
	if err != nil {
		return err
	}
	if reflect.DeepEqual(obj, result) {
		fmt.Fprintf(c.OutOrStdout(), "No fields are ignored for '%s'\n", key)
		return nil
	}
	fmt.Fprintln(c.OutOrStdout(), "Following fields are ignored:")
	_, err = nativeObjectDiff(c, obj, result)
	return err
}

func overrideHealth(c *cobra.Command, obj map[string]any, key string, rules map[string]resourceCustomization) error {
	b, err := json.Marshal(obj)
	if err != nil {
		return err
	}
	res := new(unstructured.Unstructured)
	if err := res.UnmarshalJSON(b); err != nil {
		return errors.New("invalid Kubernetes resource")
	}
	cfg := rules[key]
	if cfg.Health == "" {
		for _, n := range slices.Sorted(maps.Keys(rules)) {
			if ok, _ := path.Match(n, key); ok && rules[n].Health != "" {
				cfg = rules[n]
				break
			}
		}
	}
	if cfg.Health == "" {
		cfg.Health, err = customize.Builtin(key, "health.lua")
		if err != nil {
			return err
		}
		cfg.Open = true
	}
	var status *health.HealthStatus
	if cfg.Health != "" && (res.GetDeletionTimestamp() == nil || slices.Contains(res.GetFinalizers(), "argocd.argoproj.io/hook-finalizer")) {
		out, err := customize.Run(c.Context(), cfg.Health, obj, nil, cfg.Open)
		if err != nil {
			return err
		}
		status = &health.HealthStatus{}
		if string(out) != "[]" && string(out) != "null" {
			if err := json.Unmarshal(out, status); err != nil {
				return errors.New("invalid health response")
			}
			if !slices.Contains([]health.HealthStatusCode{"Healthy", "Progressing", "Missing", "Degraded", "Suspended", "Unknown"}, status.Status) {
				status.Status = "Unknown"
				status.Message = "Lua health check returned an invalid status"
			}
		}
	} else {
		status, err = health.GetResourceHealth(res, nil)
		if err != nil {
			return err
		}
	}
	if status == nil {
		fmt.Fprintf(c.OutOrStdout(), "Health script is not configured for '%s'\n", key)
		return nil
	}
	_, err = fmt.Fprintf(c.OutOrStdout(), "STATUS: %s\nMESSAGE: %s\n", status.Status, status.Message)
	return err
}

func overrideAction(c *cobra.Command, args []string, obj map[string]any, key string, rule resourceCustomization) error {
	var actions struct {
		Discovery           string `json:"discovery.lua"`
		MergeBuiltinActions bool
		Definitions         []struct {
			Name   string
			Script string `json:"action.lua"`
		}
	}
	if err := yaml.Unmarshal([]byte(rule.Actions), &actions); err != nil {
		return errors.New("invalid action definitions")
	}
	if c.Name() == "list-actions" {
		scripts := []string{}
		if actions.Discovery != "" {
			scripts = append(scripts, actions.Discovery)
		}
		if actions.Discovery == "" || actions.MergeBuiltinActions {
			script, err := customize.Builtin(key, "actions/discovery.lua")
			if err != nil {
				return err
			}
			if script != "" {
				scripts = append(scripts, script)
			}
		}
		if len(scripts) == 0 {
			fmt.Fprintf(c.OutOrStdout(), "Actions are not configured for '%s'\n", key)
			return nil
		}
		found := map[string]bool{}
		for _, script := range scripts {
			out, err := customize.Run(c.Context(), script, obj, nil, false)
			if err != nil {
				return err
			}
			if string(out) == "[]" {
				continue
			}
			var table map[string]json.RawMessage
			if err := json.Unmarshal(out, &table); err != nil {
				return errors.New("invalid action discovery result")
			}
			for name, attrs := range table {
				if _, ok := found[name]; ok {
					continue
				}
				var flags struct{ Disabled bool }
				if string(attrs) != "[]" {
					if err := json.Unmarshal(attrs, &flags); err != nil {
						return errors.New("invalid action flags")
					}
				}
				found[name] = flags.Disabled
			}
		}
		w := tabwriter.NewWriter(c.OutOrStdout(), 0, 0, 2, ' ', 0)
		fmt.Fprintln(w, "NAME\tDISABLED")
		for _, n := range slices.Sorted(maps.Keys(found)) {
			fmt.Fprintf(w, "%s\t%t\n", n, found[n])
		}
		return w.Flush()
	}
	name := args[1]
	var script string
	for _, a := range actions.Definitions {
		if a.Name == name {
			script = a.Script
			break
		}
	}
	if script == "" {
		if name == "." || name == ".." || strings.ContainsAny(name, "/\\") {
			return errors.New("invalid action name")
		}
		var err error
		script, err = customize.Builtin(key, "actions/"+name+"/action.lua")
		if err != nil {
			return err
		}
	}
	if script == "" {
		return fmt.Errorf("action %q is not configured for %s", name, key)
	}
	opts, _ := c.Flags().GetStringArray("param")
	params := map[string]string{}
	for _, arg := range opts {
		k, v, ok := strings.Cut(arg, "=")
		if !ok || k == "" {
			return errors.New("expected --param key=value")
		}
		params[k] = v
	}
	out, err := customize.Run(c.Context(), script, obj, params, false)
	if err != nil {
		return err
	}
	type change struct {
		Operation string
		Resource  json.RawMessage
	}
	changes := []change{{"patch", out}}
	if len(out) > 0 && out[0] == '[' {
		if err := json.Unmarshal(out, &changes); err != nil {
			return errors.New("invalid action result")
		}
	}
	for _, item := range changes {
		updated, err := parseManifest(item.Resource)
		if err != nil {
			return err
		}
		switch item.Operation {
		case "create":
			fmt.Fprintln(c.OutOrStdout(), "Following resource was created:")
			if err := writeNativeObject(c, updated, "yaml"); err != nil {
				return err
			}
		case "patch":
			clean := restoreLuaTypes(obj, updated)
			if reflect.DeepEqual(obj, clean) {
				fmt.Fprintln(c.OutOrStdout(), "No fields had been changed by action:", name)
				continue
			}
			fmt.Fprintln(c.OutOrStdout(), "Following fields have been changed:")
			if _, err := nativeObjectDiff(c, obj, clean); err != nil {
				return err
			}
		default:
			return errors.New("unknown resource action operation")
		}
	}
	return nil
}

// Lua tables encode empty maps as arrays, and Lua numbers use float64. Retain the original representation when an action leaves it untouched.
func restoreLuaTypes(before, after any) any {
	switch x := before.(type) {
	case map[string]any:
		if arr, ok := after.([]any); ok && len(arr) == 0 {
			return map[string]any{}
		}
		if result, ok := after.(map[string]any); ok {
			for k, v := range result {
				result[k] = restoreLuaTypes(x[k], v)
			}
		}
	case []any:
		if result, ok := after.([]any); ok {
			for i := 0; i < min(len(result), len(x)); i++ {
				result[i] = restoreLuaTypes(x[i], result[i])
			}
		}
	case json.Number:
		if n, ok := after.(json.Number); ok {
			a, e1 := x.Float64()
			b, e2 := n.Float64()
			if e1 == nil && e2 == nil && a == b {
				return x
			}
		}
	}
	return after
}
