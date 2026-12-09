package commands

import (
	"errors"
	"fmt"
	"slices"

	"github.com/spf13/cobra"
	"sigs.k8s.io/yaml"
)

func addAppRevisionFlags(c *cobra.Command) {
	f := c.Flags()
	f.String("revision", "", "Git revision")
	f.StringArray("revisions", nil, "Revisions for specific sources")
	f.Int64Slice("source-positions", nil, "One-based source positions")
	f.StringArray("source-names", nil, "Application source names")
}

func appRevisionQuery(c *cobra.Command, q map[string]string, app applicationRow) (map[string]any, error) {
	f := c.Flags()
	rev, _ := f.GetString("revision")
	revs, _ := f.GetStringArray("revisions")
	pos, _ := f.GetInt64Slice("source-positions")
	names, _ := f.GetStringArray("source-names")
	if len(pos) > 0 && len(names) > 0 {
		return nil, errors.New("use only one of --source-names and --source-positions")
	}
	if len(names) > 0 {
		for _, name := range names {
			index := slices.IndexFunc(app.Spec.Sources, func(s appSource) bool { return s.Name == name })
			if index < 0 {
				return nil, fmt.Errorf("unknown source name %q", name)
			}
			pos = append(pos, int64(index+1))
		}
	}
	if len(pos) != len(revs) {
		return nil, errors.New("--revisions requires one source position or name for each revision")
	}
	seen := map[int64]bool{}
	for _, i := range pos {
		if i < 1 || i > int64(len(app.Spec.Sources)) || seen[i] {
			return nil, errors.New("invalid or repeated source position")
		}
		seen[i] = true
	}
	if len(revs) > 0 && rev != "" {
		return nil, errors.New("choose --revision or --revisions")
	}
	req := map[string]any{"name": q["name"], "appNamespace": q["appNamespace"]}
	if rev != "" {
		req["revision"] = rev
	}
	if len(revs) > 0 {
		req["revisions"], req["sourcePositions"] = revs, pos
	}
	return req, nil
}

type appResourceDiff struct {
	Group, Kind, Namespace, Name                                    string
	LiveState, TargetState, NormalizedLiveState, PredictedLiveState string
	Modified                                                        bool
}

func managedAppDiffs(c *cobra.Command, p *profileAPI, q map[string]string) ([]appResourceDiff, error) {
	var result struct{ Items []appResourceDiff }
	err := p.client.Invoke(c.Context(), applicationService+"ManagedResources", p.token, map[string]string{"applicationName": q["name"], "appNamespace": q["appNamespace"]}, &result)
	return result.Items, err
}
func revisionManifests(c *cobra.Command, p *profileAPI, request map[string]any) ([]map[string]any, error) {
	var result struct{ Manifests []string }
	if err := p.client.Invoke(c.Context(), applicationService+"GetManifests", p.token, request, &result); err != nil {
		return nil, err
	}
	return parseAppManifests(result.Manifests)
}

func parseAppManifests(manifests []string) ([]map[string]any, error) {
	docs := make([]map[string]any, 0, len(manifests))
	for _, v := range manifests {
		doc, err := parseManifest([]byte(v))
		if err != nil {
			return nil, err
		}
		docs = append(docs, doc)
	}
	return docs, nil
}

func nativeAppManifests() nativeAction {
	c := &cobra.Command{Use: "manifests APPNAME", Short: "Print application manifests", Args: cobra.ExactArgs(1)}
	addAppRevisionFlags(c)
	c.Flags().String("source", "git", "Source of manifests (git or live)")
	c.Flags().String("local", "", "Render manifests in a local application directory")
	c.Flags().String("local-repo-root", ".", "Local repository root")
	c.Flags().StringP("app-namespace", "N", "", "Namespace of the application")
	return nativeAction{c, func(c *cobra.Command, args []string, p *profileAPI) error {
		q := applicationQuery(c, args[0])
		var app applicationRow
		if err := p.client.Invoke(c.Context(), applicationService+"Get", p.token, q, &app); err != nil {
			return err
		}
		req, err := appRevisionQuery(c, q, app)
		if err != nil {
			return err
		}
		source, _ := c.Flags().GetString("source")
		local, _ := c.Flags().GetString("local")
		var docs []map[string]any
		switch {
		case source != "git" && source != "live":
			return errors.New("unknown manifest source")
		case source == "git" && local != "":
			docs, err = renderLocalApp(c, p, q, app)
			if err != nil {
				return err
			}
			docs = slices.DeleteFunc(docs, func(d map[string]any) bool { return d["apiVersion"] == "v1" && d["kind"] == "Secret" })
		case source == "git" && (req["revision"] != nil || req["revisions"] != nil):
			docs, err = revisionManifests(c, p, req)
		default:
			var items []appResourceDiff
			items, err = managedAppDiffs(c, p, q)
			for _, r := range items {
				data := r.TargetState
				if source == "live" {
					data = r.LiveState
				}
				if data == "" || data == "null" {
					docs = append(docs, nil)
					continue
				}
				doc, e := parseManifest([]byte(data))
				if e != nil {
					return e
				}
				docs = append(docs, doc)
			}
		}
		if err != nil {
			return err
		}
		for _, doc := range docs {
			b, err := yaml.Marshal(doc)
			if err != nil {
				return err
			}
			if _, err := fmt.Fprintf(c.OutOrStdout(), "---\n%s\n", b); err != nil {
				return err
			}
		}
		return nil
	}}
}
