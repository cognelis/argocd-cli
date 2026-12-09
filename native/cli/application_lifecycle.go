package commands

import (
	"fmt"
	"strconv"

	"github.com/spf13/cobra"
)

func nativeAppDelete() nativeAction {
	c := &cobra.Command{Use: "delete [APPNAME...]", Short: "Delete applications"}
	f := c.Flags()
	f.StringP("app-namespace", "N", "", "Namespace of the application")
	f.Bool("cascade", true, "Delete application resources")
	f.StringP("propagation-policy", "p", "foreground", "Deletion propagation policy")
	f.BoolP("yes", "y", false, "Confirm deletion")
	f.StringP("selector", "l", "", "Select applications by label")
	f.Bool("wait", false, "Wait for deletion")
	return nativeAction{c, func(c *cobra.Command, args []string, p *profileAPI) error {
		f := c.Flags()
		names, err := appTargets(c, p, args, false)
		if err != nil {
			return err
		}
		cascade, _ := f.GetBool("cascade")
		yes, _ := f.GetBool("yes")
		wait, _ := f.GetBool("wait")
		policy, _ := f.GetString("propagation-policy")
		return confirmCascade(c, names, yes || !cascade, " and all its resources", func(name string) error {
			q := applicationQuery(c, name)
			req := map[string]any{"name": q["name"], "appNamespace": q["appNamespace"]}
			if f.Changed("cascade") {
				req["cascade"] = cascade
			}
			if f.Changed("propagation-policy") {
				req["propagationPolicy"] = policy
			}
			if err := p.client.Invoke(c.Context(), applicationService+"Delete", p.token, req, nil); err != nil {
				return err
			}
			if wait {
				if _, err := waitNativeApplication(c, p, q, appWaitConditions{deleted: true}, nil, false); err != nil {
					return err
				}
			}
			_, err := fmt.Fprintf(c.OutOrStdout(), "application '%s' deleted\n", name)
			return err
		})
	}}
}
func nativeAppRollback() nativeAction {
	c := &cobra.Command{Use: "rollback APPNAME [ID]", Short: "Roll back to a deployment from application history", Args: cobra.RangeArgs(1, 2)}
	nativeAppWaitFlags(c)
	c.Flags().Bool("prune", false, "Delete unexpected resources")
	return nativeAction{c, func(c *cobra.Command, args []string, p *profileAPI) error {
		q := applicationQuery(c, args[0])
		format, _ := c.Flags().GetString("output")
		if err := checkAppFormat(format); err != nil {
			return err
		}
		id := int64(-1)
		var err error
		if len(args) == 2 {
			id, err = strconv.ParseInt(args[1], 10, 64)
			if err != nil {
				return err
			}
		}
		var current applicationRow
		if err := p.client.Invoke(c.Context(), applicationService+"Get", p.token, q, &current); err != nil {
			return err
		}
		history := current.Status.History
		if id == -1 {
			if len(history) < 2 {
				return fmt.Errorf("application %q should have at least two successful deployments", q["name"])
			}
			id = history[len(history)-2].ID
		} else {
			found := false
			for _, h := range history {
				if h.ID == id {
					found = true
					break
				}
			}
			if !found {
				return fmt.Errorf("application %q does not have deployment id %d in history", q["name"], id)
			}
		}
		prune, _ := c.Flags().GetBool("prune")
		if err := p.client.Invoke(c.Context(), applicationService+"Rollback", p.token, map[string]any{"name": q["name"], "appNamespace": q["appNamespace"], "id": id, "prune": prune}, nil); err != nil {
			return err
		}
		_, err = waitNativeApplication(c, p, q, appWaitConditions{operation: true}, nil, true)
		return err
	}}
}
