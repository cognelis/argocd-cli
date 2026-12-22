package commands

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"reflect"
	"strings"
	"text/tabwriter"
	"time"

	"connectrpc.com/connect"
	"github.com/spf13/cobra"
)

type appSelection struct {
	Group     string `json:"group"`
	Kind      string `json:"kind"`
	Namespace string `json:"namespace,omitempty"`
	Name      string `json:"name"`
	Exclude   bool   `json:"exclude,omitempty"`
}

func parseAppSelection(c *cobra.Command) ([]appSelection, error) {
	values, _ := c.Flags().GetStringArray("resource")
	var selections []appSelection
	for _, value := range values {
		rest, exclude := strings.CutPrefix(value, "!")
		parts := strings.Split(rest, ":")
		if len(parts) != 3 || strings.Count(parts[2], "/") > 1 {
			return nil, fmt.Errorf("invalid resource %q, expected GROUP:KIND:[NAMESPACE/]NAME", value)
		}
		namespace, name, qualified := strings.Cut(parts[2], "/")
		if !qualified {
			name = namespace
			namespace = ""
		}
		selections = append(selections, appSelection{Group: parts[0], Kind: parts[1], Namespace: namespace, Name: name, Exclude: exclude})
	}
	return selections, nil
}
func includesAppResource(r resourceRef, filters []appSelection) bool {
	hasInclude, included := false, false
	for _, f := range filters {
		matches := f.matches(r)
		if f.Exclude {
			if matches {
				return false
			}
		} else {
			hasInclude = true
			included = included || matches
		}
	}
	return !hasInclude || included
}

func (f appSelection) matches(r resourceRef) bool {
	match := func(filter, value string) bool { return filter == "*" || filter == value }
	return match(f.Group, r.Group) && match(f.Kind, r.Kind) && match(f.Name, r.Name) && (f.Namespace == "" || match(f.Namespace, r.Namespace))
}

type appWaitConditions struct {
	sync, health, suspended, degraded, deleted, hydrated, operation, submitted bool
	previous                                                                   *appOperationState
}

func (w appWaitConditions) ready(app applicationRow, filters []appSelection) bool {
	if w.deleted {
		return false
	}
	if w.operation {
		if w.submitted && (app.Status.OperationState == nil || w.previous != nil && reflect.DeepEqual(w.previous, app.Status.OperationState)) {
			return false
		}
		if app.Operation != nil {
			return false
		}
		if st := app.Status.OperationState; st != nil {
			if st.FinishedAt == nil {
				return false
			}
			dry := st.Operation.Sync != nil && st.Operation.Sync.DryRun
			if !dry && (app.Status.ReconciledAt == nil || app.Status.ReconciledAt.Before(*st.FinishedAt)) {
				return false
			}
		}
	}
	if w.hydrated {
		h := app.Status.SourceHydrator
		cur, last := h.CurrentOperation, h.LastSuccessfulOperation
		if cur == nil || last == nil || cur.Phase != "Hydrated" || cur.DrySHA != last.DrySHA || !reflect.DeepEqual(cur.SourceHydrator, last.SourceHydrator) {
			return false
		}
	}
	readyState := func(sync, health string) bool {
		healthy := !w.health && !w.suspended && !w.degraded || w.health && health == "Healthy" || w.suspended && health == "Suspended" || w.degraded && health == "Degraded"
		return (!w.sync || sync == "Synced") && healthy
	}
	if len(filters) == 0 {
		return readyState(app.Status.Sync.Status, app.Status.Health.Status)
	}
	// A missing target must not satisfy a readiness check, even when another
	// requested resource is healthy. Keep watching for newly created resources.
	matched := make([]bool, len(filters))
	for _, r := range resourceStates(app) {
		if !includesAppResource(r.resourceRef, filters) {
			continue
		}
		if !readyState(r.Status, r.Health) {
			return false
		}
		for i, filter := range filters {
			matched[i] = matched[i] || filter.matches(r.resourceRef)
		}
	}
	for i, filter := range filters {
		if !filter.Exclude && !matched[i] {
			return false
		}
	}
	return true
}
func appTargets(c *cobra.Command, p *profileAPI, args []string, union bool) ([]string, error) {
	selector, _ := c.Flags().GetString("selector")
	projects, _ := c.Flags().GetStringArray("project")
	if selector == "" && len(projects) == 0 {
		if len(args) == 0 {
			return nil, errors.New("specify an application name or --selector")
		}
		return args, nil
	}
	ns, _ := c.Flags().GetString("app-namespace")
	var list struct{ Items []applicationRow }
	query := map[string]any{"selector": selector, "appNamespace": ns}
	if len(projects) > 0 {
		query["projects"] = projects
	}
	if err := p.client.Invoke(c.Context(), applicationService+"List", p.token, query, &list); err != nil {
		return nil, err
	}
	if c.Name() == "sync" && len(list.Items) == 0 {
		return nil, errors.New("no applications match the requested filters")
	}
	names := []string{}
	if union {
		names = append(names, args...)
	}
	if len(names) == 0 && len(list.Items) == 0 {
		return nil, fmt.Errorf("no apps match selector %q", selector)
	}
	for _, a := range list.Items {
		names = append(names, a.name())
	}
	return names, nil
}

func nativeAppWait() nativeAction {
	c := &cobra.Command{Use: "wait [APPNAME...]", Short: "Wait for applications to reach the requested state"}
	f := c.Flags()
	for _, key := range []string{"sync", "health", "suspended", "degraded", "delete", "hydrated", "operation"} {
		f.Bool(key, false, "Wait for "+key)
	}
	f.StringArray("resource", nil, "Select resources by GROUP:KIND:[NAMESPACE/]NAME")
	f.StringP("selector", "l", "", "Select applications by label")
	nativeAppWaitFlags(c)
	return nativeAction{c, func(c *cobra.Command, args []string, p *profileAPI) error {
		f := c.Flags()
		on := func(k string) bool { v, _ := f.GetBool(k); return v }
		w := appWaitConditions{sync: on("sync"), health: on("health"), suspended: on("suspended"), degraded: on("degraded"), deleted: on("delete"), hydrated: on("hydrated"), operation: on("operation")}
		if w == (appWaitConditions{}) {
			w = appWaitConditions{sync: true, health: true, operation: true}
		}
		filters, err := parseAppSelection(c)
		if err != nil {
			return err
		}
		names, err := appTargets(c, p, args, true)
		if err != nil {
			return err
		}
		for _, name := range names {
			if _, err := waitNativeApplication(c, p, applicationQuery(c, name), w, filters, true); err != nil {
				return err
			}
		}
		return nil
	}}
}
func nativeAppWaitFlags(c *cobra.Command) {
	c.Flags().Uint("timeout", 0, "Stop waiting after this many seconds")
	c.Flags().StringP("output", "o", "wide", "Output format (wide, json, yaml, tree or tree=detailed)")
	c.Flags().StringP("app-namespace", "N", "", "Namespace of the application")
}

func waitNativeApplication(c *cobra.Command, p *profileAPI, query map[string]string, conditions appWaitConditions, filters []appSelection, display bool) (*appOperationState, error) {
	ctx := c.Context()
	seconds, _ := c.Flags().GetUint("timeout")
	if seconds > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(seconds)*time.Second)
		defer cancel()
	}
	format, _ := c.Flags().GetString("output")
	if err := checkAppFormat(format); err != nil {
		return nil, err
	}
	summary := display && format != "json" && format != "yaml"
	w := tabwriter.NewWriter(c.OutOrStdout(), 0, 0, 2, ' ', 0)
	if summary {
		fmt.Fprintln(w, "TIMESTAMP\tGROUP\tKIND\tNAMESPACE\tNAME\tSTATUS\tHEALTH\tHOOK\tMESSAGE")
		if err := w.Flush(); err != nil {
			return nil, err
		}
	}
	var app applicationRow
	var raw json.RawMessage
	refresh := false
	previous := map[resourceRef]appResourceState{}
	render := func() error {
		if !display {
			return nil
		}
		if !summary {
			return writeNativeObject(c, raw, format)
		}
		return renderAppState(c, p, app, query, format, false, conditions.operation, false, 0)
	}
	accept := func(event string, data json.RawMessage) error {
		var current applicationRow
		if err := json.Unmarshal(data, &current); err != nil {
			return err
		}
		if current.Metadata.Name != query["name"] || query["appNamespace"] != "" && current.Metadata.Namespace != query["appNamespace"] {
			return nil
		}
		app, raw = current, data
		if app.Operation != nil {
			conditions.previous = nil
		}
		if event == "DELETED" {
			if conditions.deleted {
				return io.EOF
			}
			return fmt.Errorf("application %q was deleted while waiting", app.name())
		}
		if conditions.ready(app, filters) {
			return io.EOF
		}
		if app.Operation != nil && (app.Operation.Sync == nil || !app.Operation.Sync.DryRun) {
			refresh = true
		}
		for _, r := range resourceStates(app) {
			if !includesAppResource(r.resourceRef, filters) {
				continue
			}
			prev, ok := previous[r.resourceRef]
			if ok && conditions.health && prev.Health != "" && prev.Health != "Unknown" && prev.Health != "Degraded" && r.Health == "Degraded" {
				if err := render(); err != nil {
					return err
				}
				return fmt.Errorf("application %q health state has transitioned from %s to Degraded", app.name(), prev.Health)
			}
			if (!ok || prev != r) && summary {
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", time.Now().Format(time.RFC3339), r.Group, r.Kind, r.Namespace, r.Name, r.Status, r.Health, r.Hook, r.Message)
			}
			previous[r.resourceRef] = r
		}
		return w.Flush()
	}
	for {
		var latest json.RawMessage
		err := p.client.Invoke(ctx, applicationService+"Get", p.token, query, &latest)
		if err == nil {
			err = accept("", latest)
			if err == nil {
				request := maps.Clone(query)
				request["resourceVersion"] = app.Metadata.ResourceVersion
				err = p.client.Watch(ctx, applicationService+"Watch", p.token, request, func(data json.RawMessage) error {
					var e struct {
						Type        string
						Application json.RawMessage
					}
					if err := json.Unmarshal(data, &e); err != nil {
						return err
					}
					return accept(e.Type, e.Application)
				})
			}
		}
		if errors.Is(err, io.EOF) || conditions.deleted && hasAPIStatus(err, connect.CodeNotFound, 404) {
			if conditions.deleted {
				if display {
					fmt.Fprintf(c.OutOrStdout(), "Application '%s' deleted\n", query["name"])
				}
				return nil, nil
			}
			operation := app.Status.OperationState
			if refresh {
				request := maps.Clone(query)
				request["refresh"] = "normal"
				if err := p.client.Invoke(ctx, applicationService+"Get", p.token, request, &raw); err != nil {
					return nil, err
				}
				app = applicationRow{}
				if err := json.Unmarshal(raw, &app); err != nil {
					return nil, err
				}
			}
			if operation != nil {
				operation.finalSyncStatus = app.Status.Sync.Status
			}
			return operation, render()
		}
		if ctx.Err() != nil {
			break
		}
		if err != nil {
			// A server can expire its RPC before the local timer fires. For a
			// bounded wait, reconnect within the original budget so we can still
			// report the last state and the application's timeout.
			boundedDeadline := seconds > 0 && hasAPIStatus(err, connect.CodeDeadlineExceeded, 504)
			if !boundedDeadline && !hasAPIStatus(err, connect.CodeUnavailable, 503) && !hasAPIStatus(err, connect.CodeOutOfRange, 410) {
				return nil, err
			}
		}
		select {
		case <-ctx.Done():
		case <-time.After(200 * time.Millisecond):
		}
		if ctx.Err() != nil {
			break
		}
	}
	if ctx.Err() == context.DeadlineExceeded && seconds > 0 {
		if len(raw) > 0 {
			if err := render(); err != nil {
				return nil, err
			}
		}
		return nil, fmt.Errorf("timed out (%ds) waiting for app %q to match the expected conditions", seconds, query["name"])
	}
	return nil, ctx.Err()
}

func checkAppFormat(format string) error {
	switch format {
	case "", "wide", "json", "yaml", "tree", "tree=detailed":
		return nil
	}
	return fmt.Errorf("unknown output format: %s", format)
}
