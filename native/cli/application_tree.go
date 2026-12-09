package commands

import (
	"fmt"
	"io"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
)

type appTreeNode struct {
	resourceRef
	UID        string
	ParentRefs []struct{ UID string }
	CreatedAt  *time.Time
	Health     struct{ Status, Message string }
}
type appTree struct{ Nodes, OrphanedNodes []appTreeNode }

func readNativeTree(c *cobra.Command, p *profileAPI, query map[string]string) (appTree, error) {
	input := map[string]string{"applicationName": query["name"], "appNamespace": query["appNamespace"]}
	if project, ok := query["project"]; ok {
		input["project"] = project
	}
	var tree appTree
	err := p.client.Invoke(c.Context(), applicationService+"ResourceTree", p.token, input, &tree)
	return tree, err
}

func nativeAppResources() nativeAction {
	c := &cobra.Command{Use: "resources APPNAME", Short: "List application resources", Args: cobra.ExactArgs(1)}
	c.Flags().StringP("app-namespace", "N", "", "Namespace of the application")
	c.Flags().String("project", "", "Project name")
	c.Flags().Bool("orphaned", false, "Show only orphaned resources")
	c.Flags().String("output", "", "Output hierarchy as tree or tree=detailed")
	return nativeAction{c, func(cmd *cobra.Command, args []string, p *profileAPI) error {
		query := applicationQuery(cmd, args[0])
		query["project"], _ = cmd.Flags().GetString("project")
		tree, err := readNativeTree(cmd, p, query)
		if err != nil {
			return err
		}
		orphan, _ := cmd.Flags().GetBool("orphaned")
		format, _ := cmd.Flags().GetString("output")
		all := !cmd.Flags().Changed("orphaned")
		w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 0, 2, ' ', 0)
		head := "GROUP\tKIND\tNAMESPACE\tNAME\tORPHANED"
		if format == "tree=detailed" {
			head += "\tAGE\tHEALTH\tREASON"
		}
		fmt.Fprintln(w, head)
		for _, part := range []struct {
			show     bool
			nodes    []appTreeNode
			orphaned string
		}{{!orphan || all, tree.Nodes, "No"}, {orphan || all, tree.OrphanedNodes, "Yes"}} {
			if part.show {
				if err := renderResourceTree(w, part.nodes, format, false, part.orphaned, nil); err != nil {
					return err
				}
			}
		}
		return w.Flush()
	}}
}

func renderResourceTree(out io.Writer, nodes []appTreeNode, format string, application bool, orphan string, states []appResourceState) error {
	var w io.Writer = out
	if application {
		t := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
		w = t
		header := "KIND/NAME\tSTATUS\tHEALTH\tMESSAGE"
		if format == "tree=detailed" {
			header = "KIND/NAME\tSTATUS\tHEALTH\tAGE\tMESSAGE\tREASON"
		}
		fmt.Fprintln(t, header)
	}
	lookup := map[resourceRef]appResourceState{}
	for _, r := range states {
		lookup[r.resourceRef] = r
	}
	row := func(n appTreeNode, prefix string) {
		if !application && format != "tree=detailed" {
			fmt.Fprintf(w, "%s%s\t%s\t%s\t%s\t%s\n", prefix, n.Group, n.Kind, n.Namespace, n.Name, orphan)
			return
		}
		age := "<unknown>"
		if n.CreatedAt != nil {
			age = resourceAge(time.Since(*n.CreatedAt))
		}
		if !application {
			fmt.Fprintf(w, "%s%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", prefix, n.Group, n.Kind, n.Namespace, n.Name, orphan, age, n.Health.Status, n.Health.Message)
			return
		}
		key := n.resourceRef
		key.Version = ""
		s, ok := lookup[key]
		health := n.Health.Status
		if ok {
			health = s.Health
		}
		fmt.Fprintf(w, "%s%s/%s\t%s\t%s\t", prefix, n.Kind, n.Name, s.Status, health)
		if format == "tree=detailed" {
			fmt.Fprintf(w, "%s\t%s\t%s\n", age, s.Message, n.Health.Message)
		} else {
			fmt.Fprintln(w, s.Message)
		}
	}
	if format != "tree" && format != "tree=detailed" {
		for _, n := range nodes {
			row(n, "")
		}
		return nil
	}
	indices := map[string]int{}
	for i, n := range nodes {
		if n.UID != "" {
			indices[n.UID] = i
		}
	}
	children := map[int][]int{}
	var roots []int
	for i, n := range nodes {
		if len(n.ParentRefs) > 0 {
			if parent, ok := indices[n.ParentRefs[0].UID]; ok {
				children[parent] = append(children[parent], i)
				continue
			}
		}
		roots = append(roots, i)
	}
	seen := make([]bool, len(nodes))
	var walk func(int, string, string)
	walk = func(i int, indent, branch string) {
		if seen[i] {
			return
		}
		seen[i] = true
		row(nodes[i], indent+branch)
		switch branch {
		case "└─":
			indent += "  "
		case "├─":
			indent += "│ "
		}
		for j, child := range children[i] {
			next := "├─"
			if j == len(children[i])-1 {
				next = "└─"
			}
			walk(child, indent, next)
		}
	}
	for _, i := range roots {
		walk(i, "", "")
	}
	for i := range nodes {
		if !seen[i] {
			walk(i, "", "")
		}
	}
	if t, ok := w.(*tabwriter.Writer); ok && application {
		return t.Flush()
	}
	return nil
}

// Kubernetes' resource age uses a second unit for short durations and a single unit for older objects.
func resourceAge(d time.Duration) string {
	s := int64(d / time.Second)
	switch {
	case s < -1:
		return "<invalid>"
	case s < 0:
		return "0s"
	case s < 120:
		return fmt.Sprintf("%ds", s)
	}
	for _, unit := range []struct {
		size, sub, compact, limit int64
		name, subName             string
	}{{60, 1, 10, 180, "m", "s"}, {3600, 60, 8, 48, "h", "m"}, {86400, 3600, 8, 730, "d", "h"}, {365 * 86400, 86400, 8, 1 << 60, "y", "d"}} {
		n := s / unit.size
		if n >= unit.limit {
			continue
		}
		text := fmt.Sprintf("%d%s", n, unit.name)
		if rem := s % unit.size / unit.sub; n < unit.compact && rem > 0 {
			text += fmt.Sprintf("%d%s", rem, unit.subName)
		}
		return text
	}
	return d.String()
}
