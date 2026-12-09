package commands

import (
	"errors"
	"fmt"
	"text/tabwriter"

	"connectrpc.com/connect"
	"github.com/cognelis/argocd-cli/native/api"
	"github.com/spf13/cobra"
)

func nativeAppActions() []nativeAction {
	list := &cobra.Command{Use: "list APPNAME", Short: "List available resource actions", Args: cobra.ExactArgs(1)}
	run := &cobra.Command{Use: "run APPNAME ACTION", Short: "Run an action on matching resources", Args: cobra.ExactArgs(2)}
	for _, c := range []*cobra.Command{list, run} {
		f := c.Flags()
		f.StringP("app-namespace", "N", "", "Namespace of the application")
		f.String("namespace", "", "Resource namespace")
		f.String("kind", "", "Resource kind")
		f.String("group", "", "Resource API group")
		f.String("resource-name", "", "Resource name")
	}
	list.Flags().StringP("out", "o", "", "Output format (json or yaml)")
	run.MarkFlagRequired("kind")
	run.Flags().Bool("all", false, "Run the action on every matching resource")
	return []nativeAction{{list, listResourceActions}, {run, runResourceActions}}
}

func listResourceActions(c *cobra.Command, args []string, p *profileAPI) error {
	app := applicationQuery(c, args[0])
	refs, err := managedResourceRefs(c, app, p, true, true)
	if err != nil {
		return err
	}
	type display struct {
		Group, Kind, Name, Action string
		Disabled                  bool
	}
	var rows []display
	for _, r := range refs {
		var result struct {
			Actions []struct {
				Name     string
				Disabled bool
			}
		}
		req := r.request(c, app)
		if err := p.client.Invoke(c.Context(), applicationService+"ListResourceActions", p.token, req, &result); err != nil {
			return err
		}
		for _, action := range result.Actions {
			rows = append(rows, display{r.Group, r.Kind, r.Name, action.Name, action.Disabled})
		}
	}
	format, _ := c.Flags().GetString("out")
	if format != "" {
		return writeNativeObject(c, rows, format)
	}
	w := tabwriter.NewWriter(c.OutOrStdout(), 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "GROUP\tKIND\tNAME\tACTION\tDISABLED")
	for _, r := range rows {
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%t\n", r.Group, r.Kind, r.Name, r.Action, r.Disabled)
	}
	return w.Flush()
}

func runResourceActions(c *cobra.Command, args []string, p *profileAPI) error {
	app := applicationQuery(c, args[0])
	all, _ := c.Flags().GetBool("all")
	refs, err := managedResourceRefs(c, app, p, true, all)
	if err != nil {
		return err
	}
	for _, r := range refs[1:] {
		if r.Group != refs[0].Group {
			return errors.New("ambiguous resource group, specify --group")
		}
	}
	for _, r := range refs {
		req := r.request(c, app)
		req["action"] = args[1]
		err := p.client.Invoke(c.Context(), applicationService+"RunResourceActionV2", p.token, req, nil)
		if err == nil {
			continue
		}
		var httpErr api.HTTPError
		if connect.CodeOf(err) != connect.CodeUnimplemented && !(errors.As(err, &httpErr) && httpErr.GRPCCode == int(connect.CodeUnimplemented)) {
			return err
		}
		fmt.Fprintln(c.OutOrStdout(), "RunResourceActionV2 is not supported by the server, falling back to RunResourceAction.")
		if err := p.client.Invoke(c.Context(), applicationService+"RunResourceAction", p.token, req, nil); err != nil {
			return err
		}
	}
	return nil
}
