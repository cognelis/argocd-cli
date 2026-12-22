package commands

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
)

// Keep the original JSON for machine output, including fields introduced by a newer server.
type applicationRow struct {
	Metadata struct {
		Name, Namespace, ResourceVersion, UID string
		Annotations                           map[string]string
	}
	Operation *appOperation
	Spec      struct {
		IgnoreDifferences []appIgnoreRule
		Project           string
		Source            appSource
		Sources           []appSource
		SourceHydrator    *struct{ DrySource, SyncSource appSource }
		Destination       struct{ Server, Name, Namespace string }
		SyncPolicy        struct {
			Automated *struct {
				Enabled *bool
				Prune   bool
			}
		}
	}
	Status struct {
		Sync       struct{ Status, Revision string }
		Health     struct{ Status string }
		Conditions []struct {
			Type, Message      string
			LastTransitionTime *time.Time
		}
		Resources      []appResourceStatus
		OperationState *appOperationState
		ReconciledAt   *time.Time
		SourceHydrator struct {
			CurrentOperation, LastSuccessfulOperation *struct {
				Phase, DrySHA  string
				SourceHydrator map[string]any
			}
		}
		History []struct{ ID int64 }
	}
}

type appSource struct {
	RepoURL, Path, Chart, TargetRevision, TargetBranch, Ref, Name string
	Helm                                                          *appHelmSource
	Kustomize                                                     *appKustomizeSource
	Directory                                                     *appDirectorySource
	Plugin                                                        *struct{ Name string }
}

type appHelmSource struct {
	ValueFiles, APIVersions []string
	Parameters              []struct {
		Name, Value string
		ForceString bool
	}
	FileParameters                                                                      []struct{ Name, Path string }
	Values, ReleaseName, Version, Namespace, KubeVersion                                string
	ValuesObject                                                                        json.RawMessage
	IgnoreMissingValueFiles, SkipCrds, SkipTests, SkipSchemaValidation, PassCredentials bool
}

type appKustomizeSource struct {
	NamePrefix, NameSuffix, Namespace, Version, KubeVersion                                                                                    string
	APIVersions, Images, Components                                                                                                            []string
	CommonLabels, CommonAnnotations                                                                                                            map[string]string
	ForceCommonLabels, ForceCommonAnnotations, LabelWithoutSelector, LabelIncludeTemplates, CommonAnnotationsEnvsubst, IgnoreMissingComponents bool
	Replicas, Patches                                                                                                                          []map[string]any
}

type appJsonnetVar struct {
	Name, Value string
	Code        bool
}
type appDirectorySource struct {
	Recurse          bool
	Include, Exclude string
	Jsonnet          struct {
		Libs          []string
		ExtVars, TLAs []appJsonnetVar
	}
}

func (a applicationRow) source() appSource {
	if h := a.Spec.SourceHydrator; h != nil {
		src := h.SyncSource
		if src.RepoURL == "" {
			src.RepoURL = h.DrySource.RepoURL
		}
		src.TargetRevision = src.TargetBranch
		return src
	}
	if len(a.Spec.Sources) > 0 {
		return a.Spec.Sources[0]
	}
	return a.Spec.Source
}

func (a applicationRow) name() string {
	if a.Metadata.Namespace != "" {
		return a.Metadata.Namespace + "/" + a.Metadata.Name
	}
	return a.Metadata.Name
}

func (a applicationRow) columns(wide bool) []string {
	cluster := a.Spec.Destination.Server
	if cluster == "" {
		cluster = a.Spec.Destination.Name
	}
	policy := "Manual"
	if p := a.Spec.SyncPolicy.Automated; p != nil && (p.Enabled == nil || *p.Enabled) {
		policy = "Auto"
		if p.Prune {
			policy = "Auto-Prune"
		}
	}
	counts := map[string]int{}
	for _, c := range a.Status.Conditions {
		counts[c.Type]++
	}
	conditions := []string{}
	for key, n := range counts {
		if n > 1 {
			key = fmt.Sprintf("%s(%d)", key, n)
		}
		conditions = append(conditions, key)
	}
	sort.Strings(conditions)
	if len(conditions) == 0 {
		conditions = []string{"<none>"}
	}
	values := []string{a.name(), cluster, a.Spec.Destination.Namespace, a.Spec.Project, displayStatus(a.Status.Sync.Status), displayStatus(a.Status.Health.Status), policy, strings.Join(conditions, ",")}
	if wide {
		src := a.source()
		values = append(values, src.RepoURL, src.Path, src.TargetRevision)
	}
	return values
}

func displayStatus(status string) string {
	if status == "" {
		return "Unknown"
	}
	return status
}

func statusMatches(status string, choices []string) bool {
	status = displayStatus(status)
	return len(choices) == 0 || slices.ContainsFunc(choices, func(choice string) bool { return strings.EqualFold(strings.TrimSpace(choice), status) })
}

func (a applicationRow) matchingSource(repo, path string, anySource bool) (appSource, bool) {
	sources := a.Spec.Sources
	if !anySource || len(sources) == 0 || a.Spec.SourceHydrator != nil {
		sources = []appSource{a.source()}
	}
	for _, s := range sources {
		if (repo == "" || repo == s.RepoURL) && (path == "" || path == s.Path) {
			return s, true
		}
	}
	return appSource{}, false
}

func nativeApplications() []nativeAction {
	list := &cobra.Command{Use: "list", Short: "List applications", Args: cobra.NoArgs}
	f := list.Flags()
	f.StringP("output", "o", "wide", "Output format. One of: wide|name|json|yaml")
	f.StringP("selector", "l", "", "Label selector")
	f.StringArrayP("project", "p", nil, "Filter by project name")
	f.StringP("repo", "r", "", "Filter by source repository")
	f.StringP("app-namespace", "N", "", "Only list applications in this namespace")
	f.StringP("cluster", "c", "", "Filter by cluster name or URL")
	f.StringP("path", "P", "", "Filter by source path")
	f.Bool("any-source", false, "Match repository and path on any one source, not just the first")
	statuses := []struct {
		name   string
		values []string
	}{
		{"health-status", []string{"Healthy", "Progressing", "Degraded", "Suspended", "Missing", "Unknown"}},
		{"sync-status", []string{"Synced", "OutOfSync", "Unknown"}},
	}
	for _, filter := range statuses {
		f.StringSlice(filter.name, nil, "Filter by status (comma-separated): "+strings.Join(filter.values, ", "))
		_ = list.RegisterFlagCompletionFunc(filter.name, cobra.FixedCompletions(filter.values, cobra.ShellCompDirectiveNoFileComp))
	}
	list.Args = func(cmd *cobra.Command, args []string) error {
		if err := cobra.NoArgs(cmd, args); err != nil {
			return err
		}
		for _, filter := range statuses {
			selected, _ := cmd.Flags().GetStringSlice(filter.name)
			if cmd.Flags().Changed(filter.name) && len(selected) == 0 {
				return fmt.Errorf("--%s requires a status", filter.name)
			}
			for _, value := range selected {
				value = strings.TrimSpace(value)
				if value == "" || !statusMatches(value, filter.values) {
					return fmt.Errorf("invalid --%s %q (choose %s)", filter.name, value, strings.Join(filter.values, ", "))
				}
			}
		}
		return nil
	}
	patch := &cobra.Command{Use: "patch APPNAME", Short: "Patch application", Args: cobra.ExactArgs(1)}
	patch.Flags().String("patch", "", "Patch body")
	patch.Flags().String("type", "json", "Patch type (json or merge)")
	stop := &cobra.Command{Use: "terminate-op APPNAME", Short: "Terminate the running application operation", Args: cobra.ExactArgs(1)}
	for _, cmd := range []*cobra.Command{patch, stop} {
		cmd.Flags().StringP("app-namespace", "N", "", "Namespace of the application")
	}
	actions := []nativeAction{{list, listApplications}, {patch, patchApplication}, {stop, terminateApplication}, nativeLogCommand(), nativeHistoryCommand(), nativeAppGet(), nativeAppManifests(), nativeAppSync(), nativeAppDiff(), nativeAppResources(), nativeAppWait(), nativeAppRollback(), nativeAppDelete()}
	actions = append(actions, nativeAppEdits()...)
	actions = append(actions, nativeAppSpecCommands()...)
	return append(actions, nativeResourceCommands()...)
}

func applicationQuery(cmd *cobra.Command, arg string) map[string]string {
	namespace, _ := cmd.Flags().GetString("app-namespace")
	name := arg
	if ns, app, qualified := strings.Cut(arg, "/"); qualified {
		namespace, name = ns, app
	}
	return map[string]string{"name": name, "appNamespace": namespace}
}

func patchApplication(cmd *cobra.Command, args []string, p *profileAPI) error {
	query := applicationQuery(cmd, args[0])
	query["patch"], _ = cmd.Flags().GetString("patch")
	query["patchType"], _ = cmd.Flags().GetString("type")
	var app json.RawMessage
	if err := p.client.Invoke(cmd.Context(), "/application.ApplicationService/Patch", p.token, query, &app); err != nil {
		return err
	}
	return writeNativeObject(cmd, app, "yaml")
}

func terminateApplication(cmd *cobra.Command, args []string, p *profileAPI) error {
	query := applicationQuery(cmd, args[0])
	if err := p.client.Invoke(cmd.Context(), "/application.ApplicationService/TerminateOperation", p.token, query, nil); err != nil {
		return err
	}
	_, err := fmt.Fprintf(cmd.OutOrStdout(), "Application '%s' operation terminating\n", query["name"])
	return err
}

func listApplications(cmd *cobra.Command, _ []string, p *profileAPI) error {
	f := cmd.Flags()
	selector, _ := f.GetString("selector")
	namespace, _ := f.GetString("app-namespace")
	var apps struct{ Items []json.RawMessage }
	err := p.client.Invoke(cmd.Context(), "/application.ApplicationService/List", p.token, map[string]string{"selector": selector, "appNamespace": namespace}, &apps)
	if err != nil {
		return err
	}
	anySource, _ := f.GetBool("any-source")
	health, _ := f.GetStringSlice("health-status")
	syncStatus, _ := f.GetStringSlice("sync-status")
	projects, _ := f.GetStringArray("project")
	repo, _ := f.GetString("repo")
	cluster, _ := f.GetString("cluster")
	path, _ := f.GetString("path")
	format, _ := f.GetString("output")
	rows := make([]applicationRow, 0, len(apps.Items))
	raw := make([]json.RawMessage, 0, len(apps.Items))
	for _, item := range apps.Items {
		var a applicationRow
		if err := json.Unmarshal(item, &a); err != nil {
			return err
		}
		if a.Spec.Project == "" {
			a.Spec.Project = "default"
		}
		if len(projects) > 0 && !slices.Contains(projects, a.Spec.Project) || cluster != "" && cluster != a.Spec.Destination.Server && cluster != a.Spec.Destination.Name {
			continue
		}
		if !statusMatches(a.Status.Sync.Status, syncStatus) || !statusMatches(a.Status.Health.Status, health) {
			continue
		}
		src, ok := a.matchingSource(repo, path, anySource)
		if !ok {
			continue
		}
		// Only the display row changes. Machine output uses the original item.
		if anySource && len(a.Spec.Sources) > 0 {
			a.Spec.Sources = []appSource{src}
		}
		rows = append(rows, a)
		raw = append(raw, item)
	}
	switch format {
	case "json", "yaml":
		return writeNativeObject(cmd, raw, format)
	case "name":
		for _, a := range rows {
			if _, err := fmt.Fprintln(cmd.OutOrStdout(), a.name()); err != nil {
				return err
			}
		}
		return nil
	case "", "wide":
		return writeApplicationRows(cmd, rows, format)
	default:
		return fmt.Errorf("unknown output format: %s", format)
	}
}

func writeApplicationRows(cmd *cobra.Command, rows []applicationRow, format string) error {
	w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 0, 2, ' ', 0)
	header := "NAME\tCLUSTER\tNAMESPACE\tPROJECT\tSTATUS\tHEALTH\tSYNCPOLICY\tCONDITIONS"
	if format == "wide" {
		header += "\tREPO\tPATH\tTARGET"
	}
	fmt.Fprintln(w, header)
	for _, a := range rows {
		fmt.Fprintln(w, strings.Join(a.columns(format == "wide"), "\t"))
	}
	return w.Flush()
}
