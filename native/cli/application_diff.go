package commands

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/spf13/cobra"
	"golang.org/x/sync/errgroup"
)

type appDiffExit int

func (appDiffExit) Error() string { return "application differences found" }

func nativeAppDiff() nativeAction {
	c := &cobra.Command{Use: "diff APPNAME", Short: "Compare the desired and live application manifests", Args: cobra.ExactArgs(1)}
	f := c.Flags()
	addAppRevisionFlags(c)
	addAppDiffOptions(c)
	f.Bool("refresh", false, "Refresh the application")
	f.Bool("hard-refresh", false, "Refresh the application and manifest cache")
	f.Bool("exit-code", true, "Return the diff exit code when differences are found")
	f.Int("diff-exit-code", 1, "Exit code for differences")
	f.String("local", "", "Compare live resources to local manifests")
	f.String("local-repo-root", "/", "Root of the local repository")
	f.Bool("server-side-generate", false, "Send selected local files to the repo server for generation")
	f.Bool("server-side-diff", false, "Ask the Argo CD server to calculate resource diffs")
	f.StringArray("local-include", []string{"*.yaml", "*.yml", "*.json"}, "Filename patterns to send with --server-side-generate")
	f.StringP("app-namespace", "N", "", "Namespace of the application")
	return nativeAction{c, func(c *cobra.Command, args []string, p *profileAPI) error {
		f := c.Flags()
		q := applicationQuery(c, args[0])
		query := maps.Clone(q)
		if yes, _ := f.GetBool("hard-refresh"); yes {
			query["refresh"] = "hard"
		} else if yes, _ := f.GetBool("refresh"); yes {
			query["refresh"] = "normal"
		}
		var app applicationRow
		if err := p.client.Invoke(c.Context(), applicationService+"Get", p.token, query, &app); err != nil {
			return err
		}
		rev, err := appRevisionQuery(c, q, app)
		if err != nil {
			return err
		}
		local, _ := f.GetString("local")
		upload, _ := f.GetBool("server-side-generate")
		if upload && local == "" {
			return errors.New("--server-side-generate requires --local")
		}
		var docs []map[string]any
		if local != "" {
			if rev["revision"] != nil || rev["revisions"] != nil {
				return errors.New("choose a local directory or a revision")
			}
			if upload {
				docs, err = uploadLocalManifests(c, p, q)
			} else {
				docs, err = renderLocalApp(c, p, q, app)
			}
			if err != nil {
				return err
			}
			if docs == nil {
				docs = []map[string]any{}
			}
		}
		changed, err := previewApplicationDiff(c, p, q, app, rev, docs)
		if err != nil {
			return err
		}
		code, _ := f.GetInt("diff-exit-code")
		enabled, _ := f.GetBool("exit-code")
		if changed && enabled && code != 0 {
			return appDiffExit(code)
		}
		return nil
	}}
}

type appComparison struct {
	ref          resourceRef
	live, target map[string]any
}

func appDiffObject(value string) (map[string]any, error) {
	if value == "" || value == "null" {
		return nil, nil
	}
	return parseManifest([]byte(value))
}
func skipAppDiff(obj map[string]any) bool {
	if obj == nil {
		return false
	}
	r := manifestRef(obj)
	if r.Group == "" && r.Kind == "Secret" {
		return true
	}
	meta, _ := obj["metadata"].(map[string]any)
	a, _ := meta["annotations"].(map[string]any)
	return a["argocd.argoproj.io/hook"] != nil || a["helm.sh/hook"] != nil
}
func previewApplicationDiff(c *cobra.Command, p *profileAPI, q map[string]string, app applicationRow, rev map[string]any, targets []map[string]any) (bool, error) {
	f := c.Flags()
	concurrency, _ := f.GetInt("server-side-diff-concurrency")
	kb, _ := f.GetInt("server-side-diff-max-batch-kb")
	if concurrency == 0 || concurrency < -1 || kb <= 0 {
		return false, errors.New("invalid server-side diff batch settings")
	}
	items, err := managedAppDiffs(c, p, q)
	if err != nil {
		return false, err
	}
	serverSide := slices.Contains(strings.Split(app.Metadata.Annotations["argocd.argoproj.io/compare-options"], ","), "ServerSideDiff=true")
	if f.Changed("server-side-diff") {
		serverSide, _ = f.GetBool("server-side-diff")
	}
	if rev["revision"] != nil || rev["revisions"] != nil {
		if hard, _ := f.GetBool("hard-refresh"); hard {
			rev = maps.Clone(rev)
			rev["noCache"] = true
		}
		targets, err = revisionManifests(c, p, rev)
		if err != nil {
			return false, err
		}
	}
	pairs := map[string]*appComparison{}
	key := func(r resourceRef) string { return strings.Join([]string{r.Group, r.Kind, r.Namespace, r.Name}, "/") }
	scoped := map[[2]string]bool{}
	normalized := map[string]bool{}
	for _, item := range items {
		if item.Group == "" && item.Kind == "Secret" {
			continue
		}
		live, err := appDiffObject(item.LiveState)
		if err != nil {
			return false, err
		}
		target, err := appDiffObject(item.TargetState)
		if err != nil {
			return false, err
		}
		if skipAppDiff(live) || skipAppDiff(target) {
			continue
		}
		r := resourceRef{Group: item.Group, Kind: item.Kind, Namespace: item.Namespace, Name: item.Name}
		if r.Kind == "" {
			r = manifestRef(live)
			if r.Kind == "" {
				r = manifestRef(target)
			}
		}
		scoped[[2]string{r.Group, r.Kind}] = r.Namespace != ""
		if targets != nil {
			target = nil
		} else if !serverSide && (item.NormalizedLiveState != "" || item.PredictedLiveState != "") {
			live, err = appDiffObject(item.NormalizedLiveState)
			if err != nil {
				return false, err
			}
			target, err = appDiffObject(item.PredictedLiveState)
			if err != nil {
				return false, err
			}
			normalized[key(r)] = true
		}
		pairs[key(r)] = &appComparison{r, live, target}
	}
	for _, target := range targets {
		if skipAppDiff(target) {
			continue
		}
		r := manifestRef(target)
		if r.Namespace == "" && scoped[[2]string{r.Group, r.Kind}] {
			r.Namespace = app.Spec.Destination.Namespace
			meta, err := appSubobject(target, "metadata")
			if err != nil {
				return false, err
			}
			meta["namespace"] = r.Namespace
		}
		k := key(r)
		if pairs[k] == nil {
			pairs[k] = &appComparison{ref: r}
		}
		pairs[k].target = target
	}
	ordered := make([]*appComparison, 0, len(pairs))
	var rules []appIgnoreRule
	needsLocalRules := false
	for _, k := range slices.Sorted(maps.Keys(pairs)) {
		pair := pairs[k]
		if pair.live == nil && pair.target == nil {
			continue
		}
		if !normalized[k] && pair.live != nil && pair.target != nil && !serverSide {
			needsLocalRules = true
		}
		ordered = append(ordered, pair)
	}
	if serverSide {
		if err := serverAppDiffs(c, p, q, app.Spec.Project, ordered, concurrency, kb); err != nil {
			return false, err
		}
	} else if needsLocalRules {
		rules, err = appDiffRules(c, p, app)
		if err != nil {
			return false, err
		}
	}
	found := false
	for _, pair := range ordered {
		if !serverSide && !normalized[key(pair.ref)] && pair.live != nil && pair.target != nil {
			if err := normalizeAppPair(c, pair, rules); err != nil {
				return false, err
			}
		}
		if reflect.DeepEqual(pair.live, pair.target) || skipAppDiff(pair.live) || skipAppDiff(pair.target) {
			continue
		}
		r := pair.ref
		fmt.Fprintf(c.OutOrStdout(), "===== %s/%s %s/%s ======\n", r.Group, r.Kind, r.Namespace, r.Name)
		var live, target any
		if pair.live != nil {
			live = pair.live
		}
		if pair.target != nil {
			target = pair.target
		}
		if _, err := nativeObjectDiff(c, live, target); err != nil {
			return false, err
		}
		found = true
	}
	return found, nil
}

func serverAppDiffs(c *cobra.Command, p *profileAPI, q map[string]string, project string, pairs []*appComparison, concurrency, kb int) error {
	group, ctx := errgroup.WithContext(c.Context())
	group.SetLimit(concurrency)
	for start := 0; start < len(pairs); {
		end, size := start, 0
		var resources []map[string]string
		var targets []string
		for end < len(pairs) {
			pair := pairs[end]
			r := pair.ref
			live := map[string]string{"name": r.Name, "namespace": r.Namespace, "group": r.Group, "kind": r.Kind}
			target := ""
			if pair.live != nil {
				b, err := json.Marshal(pair.live)
				if err != nil {
					return err
				}
				live["liveState"] = string(b)
			}
			if pair.target != nil {
				b, err := json.Marshal(pair.target)
				if err != nil {
					return err
				}
				target = string(b)
			}
			n := len(target) + len(live["liveState"])
			if end > start && size+n > kb*1024 {
				break
			}
			resources = append(resources, live)
			targets = append(targets, target)
			size += n
			end++
		}
		batch := pairs[start:end]
		group.Go(func() error {
			var res struct{ Items []appResourceDiff }
			req := map[string]any{"appName": q["name"], "appNamespace": q["appNamespace"], "project": project, "liveResources": resources, "targetManifests": targets}
			if err := p.client.Invoke(ctx, applicationService+"ServerSideDiff", p.token, req, &res); err != nil {
				return err
			}
			if len(res.Items) != len(batch) {
				return errors.New("incomplete server-side diff response")
			}
			for i, r := range res.Items {
				var err error
				batch[i].live, err = appDiffObject(r.LiveState)
				if err != nil {
					return err
				}
				batch[i].target, err = appDiffObject(r.TargetState)
				if err != nil {
					return err
				}
				if !r.Modified && batch[i].live != nil && batch[i].target != nil {
					batch[i].target = batch[i].live
				}
			}
			return nil
		})
		start = end
	}
	return group.Wait()
}
