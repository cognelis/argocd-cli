package commands

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/cognelis/argocd-cli/native/patchschema"
	jsonpatch "github.com/evanphx/json-patch/v5"
	"github.com/gobwas/glob"
	"github.com/itchyny/gojq"
	"github.com/spf13/cobra"
	"k8s.io/apimachinery/pkg/util/jsonmergepatch"
	"k8s.io/apimachinery/pkg/util/strategicpatch"
	kjson "sigs.k8s.io/json"
	"sigs.k8s.io/structured-merge-diff/v6/fieldpath"
	"sigs.k8s.io/structured-merge-diff/v6/typed"
	"sigs.k8s.io/yaml"
)

const appLastApplied = "kubectl.kubernetes.io/last-applied-configuration"

type appIgnoreRule struct {
	Group, Kind, Namespace, Name                           string
	JSONPointers, JQPathExpressions, ManagedFieldsManagers []string
}

func appDiffRules(c *cobra.Command, p *profileAPI, app applicationRow) ([]appIgnoreRule, error) {
	var settings struct {
		ResourceOverrides map[string]struct{ IgnoreDifferences json.RawMessage }
	}
	if err := p.client.Invoke(c.Context(), "/cluster.SettingsService/Get", p.token, nil, &settings); err != nil {
		return nil, err
	}
	rules := slices.Clone(app.Spec.IgnoreDifferences)
	for _, key := range slices.Sorted(maps.Keys(settings.ResourceOverrides)) {
		raw := settings.ResourceOverrides[key].IgnoreDifferences
		if len(raw) == 0 || string(raw) == "null" {
			continue
		}
		var rule appIgnoreRule
		if raw[0] == '"' {
			var y string
			if err := json.Unmarshal(raw, &y); err != nil {
				return nil, err
			}
			if err := yaml.Unmarshal([]byte(y), &rule); err != nil {
				return nil, err
			}
		} else if err := json.Unmarshal(raw, &rule); err != nil {
			return nil, err
		}
		group, kind, ok := strings.Cut(key, "/")
		if !ok {
			group, kind = "", key
			if key == "all" {
				group, kind = "*", "*"
			}
		}
		rule.Group, rule.Kind = group, kind
		rules = append(rules, rule)
	}
	return rules, nil
}
func matchesIgnoreRule(rule appIgnoreRule, r resourceRef) bool {
	match := func(p, v string) bool {
		if p == v {
			return true
		}
		g, err := glob.Compile(p)
		return err == nil && g.Match(v)
	}
	return match(rule.Group, r.Group) && match(rule.Kind, r.Kind) && (rule.Name == "" || rule.Name == r.Name) && (rule.Namespace == "" || rule.Namespace == r.Namespace)
}
func ignoreAppFields(c *cobra.Command, obj map[string]any, rule appIgnoreRule) (map[string]any, error) {
	for _, ptr := range rule.JSONPointers {
		b, err := json.Marshal([]map[string]string{{"op": "remove", "path": ptr}})
		if err != nil {
			return nil, err
		}
		patch, err := jsonpatch.DecodePatch(b)
		if err != nil {
			return nil, err
		}
		data, err := json.Marshal(obj)
		if err != nil {
			return nil, err
		}
		opts := jsonpatch.NewApplyOptions()
		opts.AllowMissingPathOnRemove = true
		opts.SupportNegativeIndices = false
		out, err := patch.ApplyWithOptions(data, opts)
		if err != nil {
			return nil, err
		}
		obj, err = appDiffObject(string(out))
		if err != nil {
			return nil, err
		}
	}
	duration := time.Second
	if c.Flags().Lookup("ignore-normalizer-jq-execution-timeout") != nil {
		duration, _ = c.Flags().GetDuration("ignore-normalizer-jq-execution-timeout")
	}
	for _, expr := range rule.JQPathExpressions {
		parsed, err := gojq.Parse("del(" + expr + ")")
		if err != nil {
			return nil, err
		}
		code, err := gojq.Compile(parsed)
		if err != nil {
			return nil, err
		}
		ctx, cancel := context.WithTimeout(c.Context(), duration)
		v, ok := code.RunWithContext(ctx, obj).Next()
		cancel()
		if !ok {
			return nil, errors.New("JQ normalization produced no object")
		}
		if err, ok := v.(error); ok {
			return nil, fmt.Errorf("JQ normalization: %w", err)
		}
		obj, ok = v.(map[string]any)
		if !ok {
			return nil, errors.New("JQ normalization returned an invalid object")
		}
	}
	return obj, nil
}
func ignoreAppManagers(live, target map[string]any, managers []string) (map[string]any, map[string]any, error) {
	meta, _ := live["metadata"].(map[string]any)
	fields, _ := meta["managedFields"].([]any)
	if len(managers) == 0 || len(fields) == 0 {
		return live, target, nil
	}
	convert := func(obj map[string]any) (*typed.TypedValue, error) {
		raw, err := json.Marshal(obj)
		if err != nil {
			return nil, err
		}
		var value map[string]any
		if err := kjson.UnmarshalCaseSensitivePreserveInts(raw, &value); err != nil {
			return nil, err
		}
		return typed.DeducedParseableType.FromUnstructured(value)
	}
	a, err := convert(live)
	if err != nil {
		return nil, nil, err
	}
	b, err := convert(target)
	if err != nil {
		return nil, nil, err
	}
	diff, err := a.Compare(b)
	if err != nil {
		return nil, nil, err
	}
	for _, entry := range fields {
		f, _ := entry.(map[string]any)
		name, _ := f["manager"].(string)
		if !slices.Contains(managers, name) || f["fieldsV1"] == nil {
			continue
		}
		raw, err := json.Marshal(f["fieldsV1"])
		if err != nil {
			return nil, nil, err
		}
		set := fieldpath.NewSet()
		if err := set.FromJSON(bytes.NewReader(raw)); err != nil {
			return nil, nil, err
		}
		ignore := set.Intersection(diff.Modified)
		a, b = a.RemoveItems(ignore), b.RemoveItems(ignore)
	}
	l, ok := a.AsValue().Unstructured().(map[string]any)
	if !ok {
		return nil, nil, errors.New("invalid normalized live object")
	}
	t, ok := b.AsValue().Unstructured().(map[string]any)
	if !ok {
		return nil, nil, errors.New("invalid normalized target object")
	}
	return l, t, nil
}

func normalizeAppPair(c *cobra.Command, pair *appComparison, rules []appIgnoreRule) error {
	live, target := pair.live, pair.target
	meta, _ := live["metadata"].(map[string]any)
	annotations, _ := meta["annotations"].(map[string]any)
	last, _ := annotations[appLastApplied].(string)
	var managers []string
	for _, rule := range rules {
		if !matchesIgnoreRule(rule, pair.ref) {
			continue
		}
		managers = append(managers, rule.ManagedFieldsManagers...)
		var err error
		live, err = ignoreAppFields(c, live, rule)
		if err != nil {
			return err
		}
		target, err = ignoreAppFields(c, target, rule)
		if err != nil {
			return err
		}
	}
	live, target, err := ignoreAppManagers(live, target, managers)
	if err != nil {
		return err
	}
	clean := func(obj map[string]any) {
		delete(obj, "status")
		meta, _ := obj["metadata"].(map[string]any)
		for _, k := range []string{"creationTimestamp", "generation", "managedFields", "resourceVersion", "uid", "selfLink"} {
			delete(meta, k)
		}
		a, _ := meta["annotations"].(map[string]any)
		delete(a, appLastApplied)
		if len(a) == 0 {
			delete(meta, "annotations")
		}
	}
	clean(live)
	clean(target)
	orig := target
	if last != "" {
		if o, err := parseManifest([]byte(last)); err == nil {
			clean(o)
			for _, rule := range rules {
				if matchesIgnoreRule(rule, pair.ref) {
					o, err = ignoreAppFields(c, o, rule)
					if err != nil {
						return err
					}
				}
			}
			orig = o
		}
	}
	l, err := json.Marshal(live)
	if err != nil {
		return err
	}
	t, err := json.Marshal(target)
	if err != nil {
		return err
	}
	o, err := json.Marshal(orig)
	if err != nil {
		return err
	}
	gvk := manifestRef(target)
	lookup, err := patchschema.Lookup(gvk.Group, gvk.Version, gvk.Kind)
	if err != nil {
		return err
	}
	var predicted []byte
	if lookup != nil {
		patch, err := strategicpatch.CreateThreeWayMergePatch(o, t, l, lookup, true)
		if err != nil {
			return err
		}
		predicted, err = strategicpatch.StrategicMergePatchUsingLookupPatchMeta(l, patch, lookup)
		if err != nil {
			return err
		}
	} else {
		patch, err := jsonmergepatch.CreateThreeWayJSONMergePatch(o, t, l)
		if err != nil {
			return err
		}
		predicted, err = jsonpatch.MergePatch(l, patch)
		if err != nil {
			return err
		}
	}
	pair.live, err = appDiffObject(string(l))
	if err != nil {
		return err
	}
	pair.target, err = appDiffObject(string(predicted))
	return err
}
