package commands

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/spf13/cobra"
)

var appDestinationFields = map[string]string{"project": "project", "dest-name": "destination.name", "dest-server": "destination.server", "dest-namespace": "destination.namespace", "revision-history-limit": "revisionHistoryLimit"}
var appHydratorFields = map[string]string{"dry-source-repo": "sourceHydrator.drySource.repoURL", "dry-source-path": "sourceHydrator.drySource.path", "dry-source-revision": "sourceHydrator.drySource.targetRevision", "sync-source-branch": "sourceHydrator.syncSource.targetBranch", "sync-source-path": "sourceHydrator.syncSource.path", "hydrate-to-branch": "sourceHydrator.hydrateTo.targetBranch"}

func setNativeSyncPolicy(c *cobra.Command, spec map[string]any) (bool, error) {
	f := c.Flags()
	flags := []string{"sync-policy", "sync-option", "sync-retry-limit", "sync-retry-refresh", "auto-prune", "self-heal", "allow-empty"}
	if !slices.ContainsFunc(flags, f.Changed) {
		return false, nil
	}
	policy, err := appSubobject(spec, "syncPolicy")
	if err != nil {
		return false, err
	}
	if f.Changed("sync-policy") {
		mode, _ := f.GetString("sync-policy")
		switch mode {
		case "none", "manual":
			delete(policy, "automated")
		case "auto", "automatic", "automated":
			policy["automated"] = map[string]any{}
		default:
			return false, errors.New("invalid --sync-policy")
		}
	}
	if f.Changed("sync-option") {
		options, err := ruleEntries(policy, "syncOptions")
		if err != nil {
			return false, err
		}
		values, _ := f.GetStringArray("sync-option")
		for _, value := range values {
			if remove, ok := strings.CutPrefix(value, "!"); ok {
				options = slices.DeleteFunc(options, func(v any) bool { return v == remove })
			} else if !slices.Contains(options, any(value)) {
				options = append(options, value)
			}
		}
		if len(options) == 0 {
			delete(policy, "syncOptions")
		} else {
			policy["syncOptions"] = options
		}
	}
	if f.Changed("sync-retry-limit") {
		limit, _ := f.GetInt64("sync-retry-limit")
		if limit < 0 {
			return false, errors.New("negative retry limit")
		}
		if limit == 0 {
			delete(policy, "retry")
		} else {
			d, _ := f.GetDuration("sync-retry-backoff-duration")
			max, _ := f.GetDuration("sync-retry-backoff-max-duration")
			factor, _ := f.GetInt64("sync-retry-backoff-factor")
			refresh, _ := f.GetBool("sync-retry-refresh")
			policy["retry"] = map[string]any{"limit": limit, "backoff": map[string]any{"duration": d.String(), "maxDuration": max.String(), "factor": factor}, "refresh": refresh}
		}
	}
	if f.Changed("sync-retry-refresh") {
		retry, err := appSubobject(policy, "retry")
		if err != nil {
			return false, err
		}
		retry["refresh"], _ = f.GetBool("sync-retry-refresh")
	}
	for flag, key := range map[string]string{"auto-prune": "prune", "self-heal": "selfHeal", "allow-empty": "allowEmpty"} {
		if !f.Changed(flag) {
			continue
		}
		if policy["automated"] == nil {
			policy["automated"] = map[string]any{"enabled": false}
		}
		auto, err := appSubobject(policy, "automated")
		if err != nil {
			return false, err
		}
		auto[key], _ = f.GetBool(flag)
	}
	if len(policy) == 0 {
		delete(spec, "syncPolicy")
	}
	return true, nil
}

func applyNativeAppSpec(c *cobra.Command, spec map[string]any, source map[string]any, sourceType string) (bool, error) {
	dest, err := applyAppFields(c, spec, appDestinationFields)
	if err != nil {
		return false, err
	}
	hydrate, err := applyAppFields(c, spec, appHydratorFields)
	if err != nil {
		return false, err
	}
	changed := false
	if hydrate {
		if b, _ := c.Flags().GetString("hydrate-to-branch"); c.Flags().Changed("hydrate-to-branch") && b == "" {
			delete(spec["sourceHydrator"].(map[string]any), "hydrateTo")
		}
	} else {
		changed, err = setSourceOptions(c, source, sourceType)
		if err != nil {
			return false, err
		}
	}
	policy, err := setNativeSyncPolicy(c, spec)
	return dest || hydrate || changed || policy, err
}

func nativeAppSpecCommands() []nativeAction {
	var commands []nativeAction
	for _, name := range []string{"set", "add-source", "create"} {
		c := &cobra.Command{Use: name + " APPNAME", Short: map[string]string{"set": "Set application options", "add-source": "Append an application source", "create": "Create an application"}[name], Args: cobra.ExactArgs(1)}
		addNativeAppSpecFlags(c)
		c.Flags().StringP("app-namespace", "N", "", "Namespace of the application")
		run := writeNativeAppSpec
		switch name {
		case "set":
			c.Flags().Int("source-position", -1, "One-based source position")
		case "create":
			c.Args = cobra.MaximumNArgs(1)
			addNativeCreateFlags(c)
			c.Flags().Bool("upsert", false, "Update an existing application")
			run = createNativeApps
		}
		commands = append(commands, nativeAction{c, run})
	}
	return commands
}

func writeNativeAppSpec(c *cobra.Command, args []string, p *profileAPI) error {
	q := applicationQuery(c, args[0])
	app, err := loadNativeApp(c, p, q)
	if err != nil {
		return err
	}
	spec := app["spec"].(map[string]any)
	sources, err := ruleEntries(spec, "sources")
	if err != nil {
		return err
	}
	add := c.Name() == "add-source"
	typ := ""
	if add {
		if len(sources) == 0 {
			return errors.New("cannot append a source unless spec.sources is defined")
		}
		source := map[string]any{}
		if _, err := setSourceOptions(c, source, ""); err != nil {
			return err
		}
		if source["repoURL"] == nil || source["repoURL"] == "" || source["path"] == nil && source["chart"] == nil && source["ref"] == nil {
			return errors.New("a new source requires --repo and --path, --helm-chart or --ref")
		}
		spec["sources"] = append(sources, source)
	} else {
		var source map[string]any
		status, _ := app["status"].(map[string]any)
		if len(sources) > 0 {
			index, err := sourceIndex(c, sources)
			if err != nil {
				return err
			}
			var ok bool
			source, ok = sources[index].(map[string]any)
			if !ok {
				return errors.New("invalid application source")
			}
			types, _ := status["sourceTypes"].([]any)
			if index < len(types) {
				typ, _ = types[index].(string)
			}
		} else {
			source, err = appSubobject(spec, "source")
			if err != nil {
				return err
			}
			typ, _ = status["sourceType"].(string)
		}
		changed, err := applyNativeAppSpec(c, spec, source, typ)
		if err != nil {
			return err
		}
		if !changed {
			return errors.New("set at least one application option")
		}
	}
	validate, _ := c.Flags().GetBool("validate")
	err = p.client.Invoke(c.Context(), applicationService+"UpdateSpec", p.token, map[string]any{"name": q["name"], "appNamespace": q["appNamespace"], "spec": spec, "validate": validate}, nil)
	if err == nil && add {
		_, err = fmt.Fprintf(c.OutOrStdout(), "Application '%s' updated successfully\n", q["name"])
	}
	return err
}
