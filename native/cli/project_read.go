package commands

import (
	"encoding/json"
	"fmt"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"
)

type projectDisplay struct {
	Metadata struct{ Name string }
	Spec     struct {
		Description                                          string
		SourceRepos, SourceNamespaces                        []string
		Destinations, DestinationServiceAccounts             []struct{ Server, Namespace, DefaultServiceAccount string }
		ClusterResourceWhitelist, NamespaceResourceBlacklist []struct{ Group, Kind string }
		SignatureKeys                                        []struct{ KeyID string }
		OrphanedResources                                    *struct {
			Warn   bool
			Ignore []json.RawMessage
		}
	}
}

func (p projectDisplay) orphaned() string {
	s := p.Spec.OrphanedResources
	if s == nil {
		return "disabled"
	}
	details := fmt.Sprintf("warn=%v", s.Warn)
	if len(s.Ignore) > 0 {
		details += fmt.Sprintf(", ignored %d", len(s.Ignore))
	}
	return "enabled (" + details + ")"
}
func (p projectDisplay) destinations() []string {
	var items []string
	for _, d := range p.Spec.Destinations {
		items = append(items, d.Server+","+d.Namespace)
	}
	return items
}
func (p projectDisplay) kinds(cluster bool) []string {
	rows := p.Spec.NamespaceResourceBlacklist
	if cluster {
		rows = p.Spec.ClusterResourceWhitelist
	}
	var kinds []string
	for _, r := range rows {
		kinds = append(kinds, r.Group+"/"+r.Kind)
	}
	return kinds
}
func projectCell(items []string, noun string, showSingle bool) string {
	if len(items) == 0 {
		return "<none>"
	}
	if len(items) == 1 && showSingle {
		return items[0]
	}
	return fmt.Sprintf("%d %s", len(items), noun)
}
func (p projectDisplay) keys() []string {
	var ids []string
	for _, key := range p.Spec.SignatureKeys {
		ids = append(ids, key.KeyID)
	}
	return ids
}

func listNativeProjects(c *cobra.Command, _ []string, client *profileAPI) error {
	var result struct{ Items []json.RawMessage }
	if err := client.client.Invoke(c.Context(), projectService+"List", client.token, nil, &result); err != nil {
		return err
	}
	format, _ := c.Flags().GetString("output")
	if format != "name" && format != "wide" && format != "" {
		return writeNativeObject(c, result.Items, format)
	}
	w := tabwriter.NewWriter(c.OutOrStdout(), 0, 0, 2, ' ', 0)
	if format != "name" {
		fmt.Fprintln(w, "NAME\tDESCRIPTION\tDESTINATIONS\tSOURCES\tCLUSTER-RESOURCE-WHITELIST\tNAMESPACE-RESOURCE-BLACKLIST\tSIGNATURE-KEYS\tORPHANED-RESOURCES\tDESTINATION-SERVICE-ACCOUNTS")
	}
	for _, item := range result.Items {
		var p projectDisplay
		if err := json.Unmarshal(item, &p); err != nil {
			return err
		}
		if format == "name" {
			fmt.Fprintln(w, p.Metadata.Name)
			continue
		}
		accounts := []string{}
		for _, a := range p.Spec.DestinationServiceAccounts {
			accounts = append(accounts, a.Server+","+a.Namespace+","+a.DefaultServiceAccount)
		}
		fmt.Fprintln(w, strings.Join([]string{p.Metadata.Name, p.Spec.Description, projectCell(p.destinations(), "destinations", true), projectCell(p.Spec.SourceRepos, "repos", true), projectCell(p.kinds(true), "resources", true), projectCell(p.kinds(false), "resources", false), projectCell(p.keys(), "key(s)", false), p.orphaned(), projectCell(accounts, "destinationServiceAccounts", true)}, "\t"))
	}
	return w.Flush()
}

func getNativeProject(c *cobra.Command, args []string, client *profileAPI) error {
	var result struct {
		Project      json.RawMessage
		Repositories []struct{ Repo string }
		Clusters     []struct{ Server string }
	}
	if err := client.client.Invoke(c.Context(), projectService+"GetDetailedProject", client.token, map[string]string{"name": args[0]}, &result); err != nil {
		return err
	}
	format, _ := c.Flags().GetString("output")
	if format != "wide" && format != "" {
		return writeNativeObject(c, result.Project, format)
	}
	var p projectDisplay
	if err := json.Unmarshal(result.Project, &p); err != nil {
		return err
	}
	repos, clusters := []string{}, []string{}
	for _, repo := range result.Repositories {
		repos = append(repos, repo.Repo)
	}
	for _, cluster := range result.Clusters {
		clusters = append(clusters, cluster.Server)
	}
	ids := strings.Join(p.keys(), ", ")
	if ids == "" {
		ids = "<none>"
	}
	for _, section := range []struct {
		label string
		lines []string
	}{
		{"Name:", []string{p.Metadata.Name}}, {"Description:", []string{p.Spec.Description}},
		{"Destinations:", p.destinations()}, {"Repositories:", p.Spec.SourceRepos}, {"Source Namespaces:", p.Spec.SourceNamespaces},
		{"Scoped Repositories:", repos}, {"Allowed Cluster Resources:", p.kinds(true)}, {"Scoped Clusters:", clusters},
		{"Denied Namespaced Resources:", p.kinds(false)}, {"Signature keys:", []string{ids}}, {"Orphaned Resources:", []string{p.orphaned()}},
	} {
		label := section.label
		if len(section.lines) == 0 {
			section.lines = []string{"<none>"}
		}
		for _, line := range section.lines {
			if _, err := fmt.Fprintf(c.OutOrStdout(), "%-29s%s\n", label, line); err != nil {
				return err
			}
			label = ""
		}
	}
	return nil
}
