package commands

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

func addAppDiffOptions(c *cobra.Command) {
	f := c.Flags()
	f.Duration("ignore-normalizer-jq-execution-timeout", time.Second, "Time limit for each JQ normalization expression")
	f.Int("server-side-diff-concurrency", -1, "Maximum concurrent server-side diff batches")
	f.Int("server-side-diff-max-batch-kb", 250, "Maximum server-side diff batch size in KiB")
}
func nativeAppSync() nativeAction {
	c := &cobra.Command{Use: "sync [APPNAME...]", Short: "Sync applications to their target state"}
	f := c.Flags()
	nativeAppWaitFlags(c)
	addAppRevisionFlags(c)
	addAppDiffOptions(c)
	f.StringP("selector", "l", "", "Select applications by Kubernetes labels")
	f.StringArray("project", nil, "Select applications in a project")
	f.StringArray("resource", nil, "Include or exclude resources by GROUP:KIND:[NAMESPACE/]NAME")
	f.StringArray("label", nil, "Select application resources by key=value")
	f.StringArray("info", nil, "Attach key=value to the operation")
	f.String("strategy", "", "Sync strategy (apply or hook)")
	f.String("local", "", "Render application files locally for sync")
	f.String("local-repo-root", "/", "Root of the local manifest repository")
	for name, info := range map[string]string{"prune": "Delete unexpected resources", "dry-run": "Preview apply", "force": "Force apply", "replace": "Allow kubectl create or replace", "server-side": "Use server-side apply", "apply-out-of-sync-only": "Sync only outdated resources", "async": "Return after submission", "assumeYes": "Confirm the reviewed changes", "preview-changes": "Review differences before sync", "retry-refresh": "Refresh revision on retry"} {
		f.Bool(name, false, info)
	}
	f.Int64("retry-limit", 0, "Number of sync retries")
	f.Duration("retry-backoff-duration", 5*time.Second, "Initial retry interval")
	f.Duration("retry-backoff-max-duration", 3*time.Minute, "Maximum retry interval")
	f.Int64("retry-backoff-factor", 2, "Retry backoff multiplier")
	return nativeAction{c, syncNativeApps}
}

func syncNativeApps(c *cobra.Command, args []string, p *profileAPI) error {
	f := c.Flags()
	on := func(name string) bool { val, _ := f.GetBool(name); return val }
	selector, _ := f.GetString("selector")
	if selector != "" && len(args) > 1 {
		return errors.New("cannot combine --selector and multiple names")
	}
	projects, _ := f.GetStringArray("project")
	if (len(args) != 1 || selector != "" || len(projects) > 0) && (f.Changed("revisions") || f.Changed("source-names") || f.Changed("source-positions")) {
		return errors.New("source revisions require exactly one named application")
	}
	format, _ := f.GetString("output")
	if err := checkAppFormat(format); err != nil {
		return err
	}
	named, err := appTargets(c, p, args, true)
	if err != nil {
		return err
	}
	strategy, _ := f.GetString("strategy")
	if strategy == "" {
		strategy = "hook"
	}
	if strategy != "hook" && strategy != "apply" {
		return errors.New("unknown sync strategy")
	}
	base := map[string]any{"dryRun": on("dry-run"), "prune": on("prune"), "strategy": map[string]any{strategy: map[string]bool{"force": on("force")}}}
	var options []string
	for _, v := range []struct{ flag, option string }{{"replace", "Replace=true"}, {"server-side", "ServerSideApply=true"}, {"apply-out-of-sync-only", "ApplyOutOfSyncOnly=true"}} {
		if on(v.flag) {
			options = append(options, v.option)
		}
	}
	if len(options) > 0 {
		base["syncOptions"] = map[string]any{"items": options}
	}
	info, _ := f.GetStringArray("info")
	items := map[string]any{}
	if err := mergeAppPairs(items, info, false); err != nil {
		return err
	}
	var infos []map[string]any
	for _, name := range slices.Sorted(maps.Keys(items)) {
		infos = append(infos, map[string]any{"name": name, "value": items[name]})
	}
	if len(infos) > 0 {
		base["infos"] = infos
	}
	limit, _ := f.GetInt64("retry-limit")
	if limit != 0 {
		delay, _ := f.GetDuration("retry-backoff-duration")
		maxDelay, _ := f.GetDuration("retry-backoff-max-duration")
		factor, _ := f.GetInt64("retry-backoff-factor")
		base["retryStrategy"] = map[string]any{"limit": limit, "refresh": on("retry-refresh"), "backoff": map[string]any{"duration": delay.String(), "maxDuration": maxDelay.String(), "factor": factor}}
	}
	filters, err := parseAppSelection(c)
	if err != nil {
		return err
	}
	vals, _ := f.GetStringArray("label")
	labels := map[string]any{}
	if err := mergeAppPairs(labels, vals, false); err != nil {
		return err
	}
	local, _ := f.GetString("local")
	seen := map[[2]string]bool{}
	for _, name := range named {
		q := applicationQuery(c, name)
		identity := [2]string{q["appNamespace"], q["name"]}
		if seen[identity] {
			continue
		}
		seen[identity] = true
		var app applicationRow
		if err := p.client.Invoke(c.Context(), applicationService+"Get", p.token, q, &app); err != nil {
			return err
		}
		if app.Metadata.Name != q["name"] || q["appNamespace"] != "" && app.Metadata.Namespace != q["appNamespace"] {
			return errors.New("unexpected application in server response")
		}
		rev, err := appRevisionQuery(c, q, app)
		if err != nil {
			return err
		}
		if len(app.Spec.Sources) > 0 && (rev["revision"] != nil || local != "") {
			return errors.New("multi-source sync uses --revisions with source positions or names")
		}
		req := maps.Clone(base)
		maps.Copy(req, rev)
		selected := slices.Clone(filters)
		if len(labels) > 0 {
			objs, err := revisionManifests(c, p, rev)
			if err != nil {
				return err
			}
			for _, obj := range objs {
				meta, _ := obj["metadata"].(map[string]any)
				values, _ := meta["labels"].(map[string]any)
				for key, match := range labels {
					if values[key] != match {
						continue
					}
					r := manifestRef(obj)
					selected = append(selected, appSelection{Group: r.Group, Kind: r.Kind, Namespace: r.Namespace, Name: r.Name})
					break
				}
			}
			if len(selected) == 0 {
				return fmt.Errorf("no matching resources for labels on %s", name)
			}
		}
		if len(selected) > 0 {
			var resources []map[string]string
			for _, r := range app.Status.Resources {
				if includesAppResource(resourceRef{Group: r.Group, Kind: r.Kind, Namespace: r.Namespace, Name: r.Name}, selected) {
					resources = append(resources, map[string]string{"group": r.Group, "kind": r.Kind, "namespace": r.Namespace, "name": r.Name})
				}
			}
			if len(resources) == 0 {
				return fmt.Errorf("no matching application resources on %s", name)
			}
			req["resources"] = resources
		}
		var docs []map[string]any
		if local != "" {
			auto := app.Spec.SyncPolicy.Automated
			if auto != nil && (auto.Enabled == nil || *auto.Enabled) && !on("dry-run") {
				return errors.New("local sync with automatic sync enabled requires --dry-run")
			}
			docs, err = renderLocalApp(c, p, q, app)
			if err != nil {
				return err
			}
			var manifests []string
			for _, obj := range docs {
				b, err := json.Marshal(obj)
				if err != nil {
					return err
				}
				manifests = append(manifests, string(b))
			}
			if len(manifests) == 0 {
				return errors.New("local sync generated no resources")
			}
			req["manifests"] = manifests
		}
		if on("preview-changes") {
			fmt.Fprintf(c.OutOrStdout(), "====== Previewing differences between live and desired state of application %s ======\n", name)
			changes, err := previewApplicationDiff(c, p, q, app, rev, docs)
			if err != nil {
				return err
			}
			if !changes {
				fmt.Fprintln(c.OutOrStdout(), "====== No Differences found ======")
				continue
			}
			if !on("assumeYes") {
				ok, err := askConfirmation(c, fmt.Sprintf("Sync application %s with these changes? [y/n] ", name))
				if err != nil {
					return err
				}
				if !ok {
					continue
				}
			}
		}
		if err := p.client.Invoke(c.Context(), applicationService+"Sync", p.token, req, nil); err != nil {
			return err
		}
		if on("async") {
			continue
		}
		result, err := waitNativeApplication(c, p, q, appWaitConditions{operation: true, submitted: true, previous: app.Status.OperationState}, selected, true)
		if err != nil {
			return err
		}
		if !on("dry-run") {
			if result == nil {
				return errors.New("sync completed without an operation result")
			}
			if result.Phase != "Succeeded" {
				return fmt.Errorf("operation completed with phase %s", result.Phase)
			}
			if len(selected) == 0 && result.finalSyncStatus != "Synced" && result.SyncResult != nil {
				count := 0
				for _, r := range result.SyncResult.Resources {
					if r.Status == "PruneSkipped" && !strings.Contains(r.Message, "no prune") {
						count++
					}
				}
				if count > 0 {
					return fmt.Errorf("%d resources require pruning", count)
				}
			}
		}
	}
	return nil
}
