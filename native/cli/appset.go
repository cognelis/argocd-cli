package commands

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"reflect"
	"strings"
	"text/tabwriter"
	"time"

	"connectrpc.com/connect"
	"github.com/cognelis/argocd-cli/native/api"
	"github.com/spf13/cobra"
	"golang.org/x/term"
	yaml2 "sigs.k8s.io/yaml/goyaml.v2"
)

const appSetService = "/applicationset.ApplicationSetService/"

func nativeAppSets() []nativeAction {
	list := &cobra.Command{Use: "list", Short: "List ApplicationSets", Args: cobra.NoArgs}
	get := &cobra.Command{Use: "get APPSET", Short: "Show an ApplicationSet", Args: cobra.ExactArgs(1)}
	create := &cobra.Command{Use: "create FILE...", Short: "Create ApplicationSets from manifests", Args: cobra.MinimumNArgs(1)}
	generate := &cobra.Command{Use: "generate FILE", Short: "Generate Applications from a template", Args: cobra.ExactArgs(1)}
	del := &cobra.Command{Use: "delete APPSET...", Short: "Delete ApplicationSets", Args: cobra.MinimumNArgs(1)}
	for _, c := range []*cobra.Command{list, get, create, generate, del} {
		c.Flags().StringP("appset-namespace", "N", "", "ApplicationSet namespace")
	}
	for _, c := range []*cobra.Command{list, get, create, generate} {
		c.Flags().StringP("output", "o", "wide", "Output format")
	}
	list.Flags().StringP("selector", "l", "", "Label selector")
	list.Flags().StringArrayP("project", "p", nil, "Filter by project")
	get.Flags().Bool("show-params", false, "Show template parameters")
	create.Flags().Bool("upsert", false, "Update an existing ApplicationSet")
	create.Flags().Bool("dry-run", false, "Preview changes on the server")
	create.Flags().Bool("wait", false, "Wait for resources to become up to date")
	del.Flags().Bool("wait", false, "Wait for deletion")
	del.Flags().BoolP("yes", "y", false, "Skip the cascade deletion prompt")
	return []nativeAction{{list, listAppSets}, {get, getAppSet}, {create, submitAppSets}, {generate, submitAppSets}, {del, deleteAppSets}}
}

func qualifiedResource(name, ns string) (string, string) {
	if scope, short, ok := strings.Cut(name, "/"); ok {
		return short, scope
	}
	return name, ns
}

type appSetSummary struct {
	Metadata struct{ Name, Namespace, ResourceVersion, UID string }
	Spec     struct {
		Template   applicationRow
		SyncPolicy *struct {
			PreserveResourcesOnDeletion bool
			ApplicationsSync            *string
		}
	}
	Status struct {
		Health     struct{ Status string }
		Conditions []struct {
			Type, Message      string
			LastTransitionTime *time.Time
			Status, Reason     string
		}
	}
}

func listAppSets(c *cobra.Command, _ []string, p *profileAPI) error {
	f := c.Flags()
	ns, _ := f.GetString("appset-namespace")
	projects, _ := f.GetStringArray("project")
	selector, _ := f.GetString("selector")
	var list struct{ Items []json.RawMessage }
	if err := p.client.Invoke(c.Context(), appSetService+"List", p.token, map[string]any{"appsetNamespace": ns, "projects": projects, "selector": selector}, &list); err != nil {
		return err
	}
	format, _ := f.GetString("output")
	if format == "json" || format == "yaml" {
		return writeNativeObject(c, list.Items, format)
	}
	if format != "" && format != "wide" && format != "name" {
		return fmt.Errorf("unknown output format: %s", format)
	}
	w := tabwriter.NewWriter(c.OutOrStdout(), 0, 0, 2, ' ', 0)
	if format != "name" {
		head := "NAME\tPROJECT\tSYNCPOLICY\tHEALTH\tCONDITIONS"
		if format == "wide" {
			head += "\tREPO\tPATH\tTARGET"
		}
		fmt.Fprintln(w, head)
	}
	for _, item := range list.Items {
		var s appSetSummary
		if err := json.Unmarshal(item, &s); err != nil {
			return err
		}
		name := s.Metadata.Name
		if s.Metadata.Namespace != "" {
			name = s.Metadata.Namespace + "/" + name
		}
		if format == "name" {
			fmt.Fprintln(w, name)
			continue
		}
		policy := "nil"
		if v := s.Spec.SyncPolicy; v != nil {
			mode := "nil"
			if v.ApplicationsSync != nil {
				mode = "*" + *v.ApplicationsSync
			}
			policy = fmt.Sprintf("&ApplicationSetSyncPolicy{PreserveResourcesOnDeletion:%t,ApplicationsSync:%s,}", v.PreserveResourcesOnDeletion, mode)
		}
		var cond []string
		for _, v := range s.Status.Conditions {
			if v.Status == "True" {
				cond = append(cond, fmt.Sprintf("{%s %s %v %s %s}", v.Type, v.Message, v.LastTransitionTime, v.Status, v.Reason))
			}
		}
		columns := []string{name, s.Spec.Template.Spec.Project, policy, s.Status.Health.Status, "[" + strings.Join(cond, " ") + "]"}
		if format == "wide" {
			src := s.Spec.Template.source()
			columns = append(columns, src.RepoURL, src.Path, src.TargetRevision)
		}
		fmt.Fprintln(w, strings.Join(columns, "\t"))
	}
	return w.Flush()
}

func getAppSet(c *cobra.Command, args []string, p *profileAPI) error {
	ns, _ := c.Flags().GetString("appset-namespace")
	name, ns := qualifiedResource(args[0], ns)
	var obj json.RawMessage
	if err := p.client.Invoke(c.Context(), appSetService+"Get", p.token, map[string]string{"name": name, "appsetNamespace": ns}, &obj); err != nil {
		return err
	}
	return showAppSet(c, obj)
}

func showAppSet(c *cobra.Command, raw json.RawMessage) error {
	format, _ := c.Flags().GetString("output")
	if format != "" && format != "wide" {
		return writeNativeObject(c, raw, format)
	}
	var s appSetSummary
	if err := json.Unmarshal(raw, &s); err != nil {
		return err
	}
	app := s.Spec.Template
	name := s.Metadata.Name
	if s.Metadata.Namespace != "" {
		name = s.Metadata.Namespace + "/" + name
	}
	cluster := app.Spec.Destination.Server
	if cluster == "" {
		cluster = app.Spec.Destination.Name
	}
	project := app.Spec.Project
	if project == "" {
		project = "default"
	}
	w := c.OutOrStdout()
	row := func(k, v string) { fmt.Fprintf(w, "%-20s%s\n", k, v) }
	row("Name:", name)
	row("Project:", project)
	row("Server:", cluster)
	row("Namespace:", app.Spec.Destination.Namespace)
	row("Health Status:", s.Status.Health.Status)
	printNativeSources(w, app)
	policy := "<none>"
	if v := app.Spec.SyncPolicy.Automated; v != nil && (v.Enabled == nil || *v.Enabled) {
		policy = "Automated"
		if v.Prune {
			policy += " (Prune)"
		}
	}
	row("SyncPolicy:", policy)
	t := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	if len(s.Status.Conditions) > 0 {
		fmt.Fprintln(w)
		fmt.Fprintln(t, "CONDITION\tSTATUS\tMESSAGE\tLAST TRANSITION")
		for _, v := range s.Status.Conditions {
			fmt.Fprintf(t, "%s\t%s\t%s\t%v\n", v.Type, v.Status, v.Message, v.LastTransitionTime)
		}
		if err := t.Flush(); err != nil {
			return err
		}
		fmt.Fprintln(w)
	}
	if show, _ := c.Flags().GetBool("show-params"); show {
		return printNativeHelm(w, app.source())
	}
	return t.Flush()
}

// Parse all input before issuing the first write, including multi-document YAML.
func nativeManifestDocuments(data []byte) ([]map[string]any, error) {
	var docs []map[string]any
	dec := yaml2.NewDecoder(bytes.NewReader(data))
	for {
		var node any
		if err := dec.Decode(&node); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return nil, errors.New("invalid Kubernetes manifest YAML")
		}
		if node == nil {
			continue
		}
		raw, err := yaml2.Marshal(node)
		if err != nil {
			return nil, err
		}
		obj, err := parseManifest(raw)
		if err != nil {
			return nil, err
		}
		docs = append(docs, obj)
	}
	return docs, nil
}

func appSetManifests(c *cobra.Command, files []string, namespace string) ([]map[string]any, error) {
	var docs []map[string]any
	for _, file := range files {
		data, err := readManifestBytes(c, file)
		if err != nil {
			return nil, err
		}
		objects, err := nativeManifestDocuments(data)
		if err != nil {
			return nil, err
		}
		for _, obj := range objects {
			meta, _ := obj["metadata"].(map[string]any)
			if name, _ := meta["name"].(string); name == "" {
				return nil, errors.New("ApplicationSet metadata.name is required")
			}
			if kind := obj["kind"]; kind != nil && kind != "ApplicationSet" {
				return nil, errors.New("expected an ApplicationSet manifest")
			}
			if ns, _ := meta["namespace"].(string); ns == "" && namespace != "" {
				meta["namespace"] = namespace
			}
			docs = append(docs, obj)
		}
	}
	if len(docs) == 0 {
		return nil, errors.New("no ApplicationSets found in input")
	}
	return docs, nil
}

func hasAPIStatus(err error, code connect.Code, httpStatus int) bool {
	var e api.HTTPError
	return connect.CodeOf(err) == code || errors.As(err, &e) && (e.GRPCCode == int(code) || e.GRPCCode == 0 && e.Status == httpStatus)
}

func submitAppSets(c *cobra.Command, args []string, p *profileAPI) error {
	f := c.Flags()
	ns, _ := f.GetString("appset-namespace")
	docs, err := appSetManifests(c, args, ns)
	if err != nil {
		return err
	}
	format, _ := f.GetString("output")
	if format != "" && format != "wide" && format != "json" && format != "yaml" {
		return fmt.Errorf("unknown output format: %s", format)
	}
	if c.Name() == "generate" {
		if len(docs) != 1 {
			return errors.New("input must contain exactly one ApplicationSet")
		}
		return generateAppSet(c, p, docs[0], format)
	}
	dry, _ := f.GetBool("dry-run")
	upsert, _ := f.GetBool("upsert")
	wait, _ := f.GetBool("wait")
	for _, obj := range docs {
		meta := obj["metadata"].(map[string]any)
		name := meta["name"].(string)
		namespace, _ := meta["namespace"].(string)
		query := map[string]string{"name": name, "appsetNamespace": namespace}
		var old, created map[string]any
		err := p.client.Invoke(c.Context(), appSetService+"Get", p.token, query, &old)
		if err != nil && !hasAPIStatus(err, connect.CodeNotFound, 404) {
			return err
		}
		if err := p.client.Invoke(c.Context(), appSetService+"Create", p.token, map[string]any{"applicationset": obj, "dryRun": dry, "upsert": upsert}, &created); err != nil {
			return err
		}
		action := "created"
		if old != nil {
			action = "unchanged"
			a, _ := old["metadata"].(map[string]any)
			b, _ := created["metadata"].(map[string]any)
			if upsert && (!reflect.DeepEqual(old["spec"], created["spec"]) || !reflect.DeepEqual(a["labels"], b["labels"]) || !reflect.DeepEqual(a["annotations"], b["annotations"]) || !reflect.DeepEqual(a["finalizers"], b["finalizers"])) {
				action = "updated"
			}
		}
		if dry {
			action += " (dry-run)"
		}
		fmt.Fprintf(c.ErrOrStderr(), "ApplicationSet '%s' %s\n", name, action)
		raw, err := json.Marshal(created)
		if err != nil {
			return err
		}
		if err := showAppSet(c, raw); err != nil {
			return err
		}
		if wait && !dry {
			if err := waitAppSet(c, p, query, false); err != nil {
				return err
			}
			fmt.Fprintf(c.ErrOrStderr(), "ApplicationSet '%s' resources are up to date\n", name)
		}
	}
	return nil
}

func generateAppSet(c *cobra.Command, p *profileAPI, doc map[string]any, format string) error {
	var result struct{ Applications []json.RawMessage }
	if err := p.client.Invoke(c.Context(), appSetService+"Generate", p.token, map[string]any{"applicationSet": doc}, &result); err != nil {
		return err
	}
	rows := make([]applicationRow, 0, len(result.Applications))
	var objs []any
	for _, raw := range result.Applications {
		if format == "json" || format == "yaml" {
			var obj map[string]any
			dec := json.NewDecoder(bytes.NewReader(raw))
			dec.UseNumber()
			if err := dec.Decode(&obj); err != nil {
				return err
			}
			obj["apiVersion"] = "argoproj.io/v1alpha1"
			obj["kind"] = "Application"
			delete(obj, "status")
			meta, _ := obj["metadata"].(map[string]any)
			delete(meta, "namespace")
			delete(meta, "creationTimestamp")
			objs = append(objs, obj)
		} else {
			var app applicationRow
			if err := json.Unmarshal(raw, &app); err != nil {
				return err
			}
			if app.Spec.Project == "" {
				app.Spec.Project = "default"
			}
			rows = append(rows, app)
		}
	}
	if format == "json" || format == "yaml" {
		if len(objs) == 1 {
			return writeNativeObject(c, objs[0], format)
		}
		return writeNativeObject(c, objs, format)
	}
	return writeApplicationRows(c, rows, format)
}

func deleteAppSets(c *cobra.Command, args []string, p *profileAPI) error {
	ns, _ := c.Flags().GetString("appset-namespace")
	yes, _ := c.Flags().GetBool("yes")
	wait, _ := c.Flags().GetBool("wait")
	return confirmCascade(c, args, yes, " and all its Applications", func(arg string) error {
		name, scope := qualifiedResource(arg, ns)
		query := map[string]string{"name": name, "appsetNamespace": scope}
		if err := p.client.Invoke(c.Context(), appSetService+"Delete", p.token, query, nil); err != nil {
			return err
		}
		if wait {
			if err := waitAppSet(c, p, query, true); err != nil {
				return err
			}
		}
		_, err := fmt.Fprintf(c.OutOrStdout(), "applicationset '%s' deleted\n", arg)
		return err
	})
}

func confirmCascade(c *cobra.Command, targets []string, yes bool, description string, remove func(string) error) error {
	file, ok := c.OutOrStdout().(*os.File)
	all := yes || !ok || !term.IsTerminal(int(file.Fd()))
	input := bufio.NewReader(c.InOrStdin())
	for _, target := range targets {
		if !all {
			choices := "y/n"
			if len(targets) > 1 {
				choices += "/a"
			}
			fmt.Fprintf(c.OutOrStdout(), "Are you sure you want to delete '%s'%s? [%s] ", target, description, choices)
			line, err := input.ReadString('\n')
			if err != nil {
				return err
			}
			answer := strings.ToLower(strings.TrimSpace(line))
			if answer == "a" && len(targets) > 1 {
				all = true
			} else if answer != "y" && answer != "yes" {
				fmt.Fprintf(c.OutOrStdout(), "The command to delete '%s' was cancelled.\n", target)
				continue
			}
		}
		if err := remove(target); err != nil {
			return err
		}
	}
	return nil
}

func waitAppSet(c *cobra.Command, p *profileAPI, query map[string]string, deleted bool) error {
	check := func(s appSetSummary) bool {
		if deleted {
			return false
		}
		for _, v := range s.Status.Conditions {
			if v.Type == "ResourcesUpToDate" {
				return v.Status == "True"
			}
		}
		return false
	}
	for {
		var current appSetSummary
		err := p.client.Invoke(c.Context(), appSetService+"Get", p.token, query, &current)
		if err != nil {
			if deleted && hasAPIStatus(err, connect.CodeNotFound, 404) {
				return nil
			}
			return err
		}
		if check(current) {
			return nil
		}
		req := map[string]string{"name": query["name"], "appSetNamespace": query["appsetNamespace"], "resourceVersion": current.Metadata.ResourceVersion}
		err = p.client.Watch(c.Context(), appSetService+"Watch", p.token, req, func(raw json.RawMessage) error {
			var e struct {
				Type           string
				ApplicationSet appSetSummary
			}
			if err := json.Unmarshal(raw, &e); err != nil {
				return err
			}
			if e.ApplicationSet.Metadata.Name != query["name"] || (query["appsetNamespace"] != "" && e.ApplicationSet.Metadata.Namespace != query["appsetNamespace"]) {
				return nil
			}
			if e.Type == "DELETED" {
				if !deleted {
					return fmt.Errorf("ApplicationSet %q was deleted before reaching ResourcesUpToDate", query["name"])
				}
				return io.EOF
			}
			if check(e.ApplicationSet) {
				return io.EOF
			}
			return nil
		})
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil && !hasAPIStatus(err, connect.CodeUnavailable, 503) && !hasAPIStatus(err, connect.CodeOutOfRange, 410) {
			return err
		}
		select {
		case <-c.Context().Done():
			return c.Context().Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}
