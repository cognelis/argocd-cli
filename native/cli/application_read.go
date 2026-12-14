package commands

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
)

type appOperation struct{ Sync *struct{ DryRun bool } }
type appOperationState struct {
	finalSyncStatus       string
	Operation             appOperation
	Phase, Message        string
	StartedAt, FinishedAt *time.Time
	SyncResult            *struct {
		Revision  string
		Revisions []string
		Resources []struct {
			Group, Kind, Namespace, Name, HookPhase, HookType, Status, Message string
		}
	}
}
type appResourceStatus struct {
	Group, Kind, Namespace, Name, Status string
	Health                               *struct{ Status string }
}
type appResourceState struct {
	resourceRef
	Status, Health, Hook, Message string
}

func resourceStates(a applicationRow) []appResourceState {
	live := make(map[resourceRef]appResourceState, len(a.Status.Resources))
	for _, r := range a.Status.Resources {
		key := resourceRef{Group: r.Group, Kind: r.Kind, Namespace: r.Namespace, Name: r.Name}
		state := appResourceState{resourceRef: key, Status: r.Status}
		if r.Health != nil {
			state.Health = r.Health.Status
		}
		live[key] = state
	}
	var states []appResourceState
	if op := a.Status.OperationState; op != nil && op.SyncResult != nil {
		for _, r := range op.SyncResult.Resources {
			key := resourceRef{Group: r.Group, Kind: r.Kind, Namespace: r.Namespace, Name: r.Name}
			state, ok := live[key]
			if !ok || r.HookType != "" {
				state = appResourceState{resourceRef: key, Status: r.HookPhase, Health: r.Status, Hook: r.HookType}
			}
			state.Message = r.Message
			states = append(states, state)
			delete(live, key)
		}
	}
	rest := make([]appResourceState, 0, len(live))
	for _, r := range live {
		rest = append(rest, r)
	}
	slices.SortFunc(rest, func(a, b appResourceState) int {
		for _, pair := range [][2]string{{a.Group, b.Group}, {a.Kind, b.Kind}, {a.Namespace, b.Namespace}, {a.Name, b.Name}} {
			if c := strings.Compare(pair[0], pair[1]); c != 0 {
				return c
			}
		}
		return 0
	})
	return append(states, rest...)
}

func nativeAppGet() nativeAction {
	c := &cobra.Command{Use: "get APPNAME", Short: "Get application details", Args: cobra.ExactArgs(1)}
	f := c.Flags()
	f.StringP("app-namespace", "N", "", "Namespace of the application")
	f.Uint("timeout", 0, "Refresh timeout in seconds")
	f.StringP("output", "o", "wide", "Output format (wide, json, yaml, tree or tree=detailed)")
	f.Bool("show-operation", false, "Show application operation")
	f.Bool("show-params", false, "Show application parameters")
	f.Bool("refresh", false, "Refresh application data")
	f.Bool("hard-refresh", false, "Refresh application data and manifest cache")
	f.Int("source-position", -1, "One-based source position")
	f.String("source-name", "", "Name of the source")
	return nativeAction{c, getNativeApplication}
}

func getNativeApplication(c *cobra.Command, args []string, p *profileAPI) error {
	f := c.Flags()
	query := applicationQuery(c, args[0])
	if hard, _ := f.GetBool("hard-refresh"); hard {
		query["refresh"] = "hard"
	} else if refresh, _ := f.GetBool("refresh"); refresh {
		query["refresh"] = "normal"
	}
	ctx := c.Context()
	seconds, _ := f.GetUint("timeout")
	if seconds > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(seconds)*time.Second)
		defer cancel()
	}
	var raw json.RawMessage
	err := p.client.Invoke(ctx, applicationService+"Get", p.token, query, &raw)
	if err != nil && seconds > 0 && errors.Is(ctx.Err(), context.DeadlineExceeded) && c.Context().Err() == nil {
		if query["refresh"] != "" {
			fmt.Fprintln(c.ErrOrStderr(), "Warning: application refresh timed out. Retrying without refresh. Results may be stale.")
		}
		delete(query, "refresh")
		err = p.client.Invoke(c.Context(), applicationService+"Get", p.token, query, &raw)
	}
	if err != nil {
		return err
	}
	var app applicationRow
	if err := json.Unmarshal(raw, &app); err != nil {
		return err
	}
	show, _ := f.GetBool("show-params")
	pos, _ := f.GetInt("source-position")
	srcName, _ := f.GetString("source-name")
	if srcName != "" {
		if pos != -1 {
			return errors.New("choose one of --source-name and --source-position")
		}
		i := slices.IndexFunc(app.Spec.Sources, func(s appSource) bool { return s.Name == srcName })
		if i < 0 {
			return fmt.Errorf("unknown source name %q", srcName)
		}
		pos = i + 1
	}
	if show && len(app.Spec.Sources) > 0 && (pos < 1 || pos > len(app.Spec.Sources)) {
		return errors.New("select a valid source position to show parameters")
	}
	format, _ := f.GetString("output")
	if format == "yaml" || format == "json" {
		return writeNativeObject(c, raw, format)
	}
	op, _ := f.GetBool("show-operation")
	return renderAppState(c, p, app, query, format, true, op, show, pos)
}

var nativeCommitSHA = regexp.MustCompile("^[0-9a-fA-F]{7,}$")

func renderAppState(c *cobra.Command, p *profileAPI, app applicationRow, query map[string]string, format string, details, operation, params bool, pos int) error {
	if format != "" && format != "wide" && format != "tree" && format != "tree=detailed" {
		return fmt.Errorf("unknown output format: %s", format)
	}
	name := app.name()
	project := app.Spec.Project
	if project == "" {
		project = "default"
	}
	var settings struct{ URL string }
	if err := p.client.Invoke(c.Context(), "/cluster.SettingsService/Get", p.token, nil, &settings); err != nil {
		return err
	}
	if settings.URL == "" {
		settings.URL = p.client.Address()
	}
	window := "Sync Allowed"
	var assigned []string
	if details {
		type syncWindow struct{ Kind, Schedule, Duration string }
		var windows struct {
			ActiveWindows, AssignedWindows []syncWindow
			CanSync                        bool
		}
		if err := p.client.Invoke(c.Context(), applicationService+"GetApplicationSyncWindows", p.token, map[string]string{"name": query["name"], "appNamespace": query["appNamespace"]}, &windows); err != nil {
			return err
		}
		hasAllow, activeAllow, activeDeny := false, false, false
		for _, v := range windows.AssignedWindows {
			hasAllow = hasAllow || v.Kind == "allow"
			assigned = append(assigned, v.Kind+":"+v.Schedule+":"+v.Duration)
		}
		for _, v := range windows.ActiveWindows {
			activeAllow = activeAllow || v.Kind == "allow"
			activeDeny = activeDeny || v.Kind == "deny"
		}
		if activeDeny || hasAllow && !activeAllow {
			if windows.CanSync {
				window = "Manual Allowed"
			} else {
				window = "Sync Denied"
			}
		}
	}
	w := c.OutOrStdout()
	row := func(k, v string) { fmt.Fprintf(w, "%-20s%s\n", k, v) }
	row("Name:", name)
	row("Project:", project)
	server := app.Spec.Destination.Server
	if server == "" {
		server = app.Spec.Destination.Name
	}
	row("Server:", server)
	row("Namespace:", app.Spec.Destination.Namespace)
	urlName := name
	if details {
		urlName = app.Metadata.Name
	}
	row("URL:", strings.TrimSuffix(settings.URL, "/")+"/applications/"+urlName)
	printNativeSources(w, app)
	row("SyncWindow:", window)
	if len(assigned) > 0 {
		row("Assigned Windows:", strings.Join(assigned, ","))
	}
	policy := "Manual"
	if a := app.Spec.SyncPolicy.Automated; a != nil && (a.Enabled == nil || *a.Enabled) {
		policy = "Automated"
		if a.Prune {
			policy += " (Prune)"
		}
	}
	row("Sync Policy:", policy)
	status, rev := app.Status.Sync.Status, app.source().TargetRevision
	switch status {
	case "Synced":
		status += " to " + rev
	case "OutOfSync":
		status += " from " + rev
	}
	if !nativeCommitSHA.MatchString(rev) && len(app.Status.Sync.Revision) > 7 {
		status += " (" + app.Status.Sync.Revision[:7] + ")"
	}
	row("Sync Status:", status)
	row("Health Status:", app.Status.Health.Status)
	t := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	if details && len(app.Status.Conditions) > 0 {
		fmt.Fprintln(w)
		fmt.Fprintln(t, "CONDITION\tMESSAGE\tLAST TRANSITION")
		for _, cond := range app.Status.Conditions {
			fmt.Fprintf(t, "%s\t%s\t%v\n", cond.Type, cond.Message, cond.LastTransitionTime)
		}
		if err := t.Flush(); err != nil {
			return err
		}
		fmt.Fprintln(w)
	}
	if st := app.Status.OperationState; operation && st != nil {
		fmt.Fprintln(w)
		if st.SyncResult != nil {
			row("Operation:", "Sync")
			revision := st.SyncResult.Revision
			if len(st.SyncResult.Revisions) > 0 {
				revision = strings.Join(st.SyncResult.Revisions, ", ")
			}
			row("Sync Revision:", revision)
		}
		row("Phase:", st.Phase)
		row("Start:", fmt.Sprint(st.StartedAt))
		row("Finished:", fmt.Sprint(st.FinishedAt))
		if st.StartedAt != nil {
			end := time.Now()
			if st.FinishedAt != nil {
				end = *st.FinishedAt
			}
			row("Duration:", (time.Duration(end.Unix()-st.StartedAt.Unix()) * time.Second).String())
		}
		if st.Message != "" {
			row("Message:", st.Message)
		}
	}
	if params {
		src := app.source()
		if pos > 0 && pos <= len(app.Spec.Sources) {
			src = app.Spec.Sources[pos-1]
		}
		if src.Helm != nil {
			if err := printNativeHelm(w, src); err != nil {
				return err
			}
		}
	}
	states := resourceStates(app)
	if strings.HasPrefix(format, "tree") {
		tree, err := readNativeTree(c, p, query)
		if err != nil {
			return err
		}
		if len(tree.Nodes) == 0 {
			return nil
		}
		fmt.Fprintln(w)
		return renderResourceTree(w, tree.Nodes, format, true, "", states)
	}
	if len(states) > 0 {
		fmt.Fprintln(w)
		fmt.Fprintln(t, "GROUP\tKIND\tNAMESPACE\tNAME\tSTATUS\tHEALTH\tHOOK\tMESSAGE")
		for _, r := range states {
			fmt.Fprintf(t, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", r.Group, r.Kind, r.Namespace, r.Name, r.Status, r.Health, r.Hook, r.Message)
		}
	}
	return t.Flush()
}

func printNativeSources(w io.Writer, app applicationRow) {
	srcs := app.Spec.Sources
	if len(srcs) == 0 {
		fmt.Fprintln(w, "Source:")
		srcs = []appSource{app.source()}
	} else {
		fmt.Fprintln(w, "Sources:")
	}
	row := func(k, v string) { fmt.Fprintf(w, "%-20s%s\n", k, v) }
	for _, src := range srcs {
		row("- Repo:", src.RepoURL)
		row("  Target:", src.TargetRevision)
		if src.Path != "" {
			row("  Path:", src.Path)
		}
		if src.Ref != "" {
			row("  Ref:", src.Ref)
		}
		if src.Helm != nil && len(src.Helm.ValueFiles) > 0 {
			row("  Helm Values:", strings.Join(src.Helm.ValueFiles, ","))
		}
		if src.Kustomize != nil && src.Kustomize.NamePrefix != "" {
			row("  Name Prefix:", src.Kustomize.NamePrefix)
		}
	}
}
func printNativeHelm(w io.Writer, src appSource) error {
	fmt.Fprintln(w)
	if src.Helm == nil {
		return nil
	}
	fmt.Fprintln(w)
	t := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(t, "NAME\tVALUE")
	for _, p := range src.Helm.Parameters {
		v := []rune(p.Value)
		if len(v) > 80 {
			v = append(v[:77], '.', '.', '.')
		}
		fmt.Fprintf(t, "%s\t%s\n", p.Name, string(v))
	}
	return t.Flush()
}
