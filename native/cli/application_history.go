package commands

import (
	"fmt"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
)

func nativeHistoryCommand() nativeAction {
	cmd := &cobra.Command{Use: "history APPNAME", Short: "Show application deployment history", Args: cobra.ExactArgs(1)}
	cmd.Flags().StringP("app-namespace", "N", "", "Namespace of the application")
	cmd.Flags().StringP("output", "o", "wide", "Output format (wide or id)")
	return nativeAction{cmd, readApplicationHistory}
}

func readApplicationHistory(cmd *cobra.Command, args []string, p *profileAPI) error {
	var app struct {
		Status struct {
			History []struct {
				ID         int64
				DeployedAt time.Time
				Source     appSource
				Sources    []appSource
				Revision   string
				Revisions  []string
			}
		}
	}
	err := p.client.Invoke(cmd.Context(), "/application.ApplicationService/Get", p.token, applicationQuery(cmd, args[0]), &app)
	if err != nil {
		return err
	}
	format, _ := cmd.Flags().GetString("output")
	w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 0, 2, ' ', 0)
	var order []string
	rows := map[string][]string{}
	for _, deployment := range app.Status.History {
		if format == "id" {
			fmt.Fprintln(w, deployment.ID)
			continue
		}
		sources, revisions := deployment.Sources, deployment.Revisions
		if sources == nil {
			sources, revisions = []appSource{deployment.Source}, []string{deployment.Revision}
		}
		for i, src := range sources {
			revision := src.TargetRevision
			if len(sources) == len(revisions) && len(revisions[i]) >= 7 {
				revision += " (" + revisions[i][:7] + ")"
			}
			if _, ok := rows[src.RepoURL]; !ok {
				order = append(order, src.RepoURL)
			}
			rows[src.RepoURL] = append(rows[src.RepoURL], fmt.Sprintf("%d\t%s\t%s", deployment.ID, deployment.DeployedAt.Local().String(), revision))
		}
	}
	for i, repo := range order {
		if i > 0 {
			fmt.Fprintln(w)
		}
		fmt.Fprintf(w, "SOURCE\t%s\nID\tDATE\tREVISION\n", repo)
		for _, row := range rows[repo] {
			fmt.Fprintln(w, row)
		}
	}
	return w.Flush()
}
