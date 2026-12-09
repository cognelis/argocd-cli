package commands

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"connectrpc.com/connect"
	"github.com/cognelis/argocd-cli/native/api"
	"github.com/spf13/cobra"
)

func nativeLogCommand() nativeAction {
	cmd := &cobra.Command{Use: "logs APPNAME", Short: "Get logs of application pods", Args: cobra.ExactArgs(1)}
	f := cmd.Flags()
	f.StringP("app-namespace", "N", "", "Namespace of the application")
	f.String("group", "", "Resource group")
	f.String("kind", "", "Resource kind")
	f.String("namespace", "", "Resource namespace")
	f.String("name", "", "Resource name")
	f.BoolP("follow", "f", false, "Stream new log lines")
	f.Int64("tail", 0, "Number of lines to show from the end")
	f.Int64("since-seconds", 0, "Show logs beginning this many seconds ago")
	f.String("until-time", "", "Show logs until this time")
	f.String("filter", "", "Only show logs containing this string")
	f.StringP("container", "c", "", "Container name")
	f.BoolP("previous", "p", false, "Read a previously terminated container")
	f.BoolP("match-case", "m", false, "Use a case-sensitive filter")
	return nativeAction{cmd, readApplicationLogs}
}

func readApplicationLogs(c *cobra.Command, args []string, p *profileAPI) error {
	f := c.Flags()
	app := applicationQuery(c, args[0])
	query := map[string]any{"name": app["name"], "appNamespace": app["appNamespace"]}
	for flag, key := range map[string]string{"group": "group", "kind": "kind", "namespace": "namespace", "name": "resourceName", "until-time": "untilTime", "filter": "filter", "container": "container"} {
		query[key], _ = f.GetString(flag)
	}
	for flag, key := range map[string]string{"follow": "follow", "previous": "previous", "match-case": "matchCase"} {
		query[key], _ = f.GetBool(flag)
	}
	query["tailLines"], _ = f.GetInt64("tail")
	query["sinceSeconds"], _ = f.GetInt64("since-seconds")
	for {
		err := p.client.Watch(c.Context(), "/application.ApplicationService/PodLogs", p.token, query, func(data json.RawMessage) error {
			var record struct {
				Content string
				Last    bool
			}
			if err := json.Unmarshal(data, &record); err != nil {
				return err
			}
			if record.Last {
				return io.EOF
			}
			_, err := fmt.Fprintln(c.OutOrStdout(), record.Content)
			return err
		})
		if err == nil || errors.Is(err, io.EOF) {
			return nil
		}
		var httpErr api.HTTPError
		unavailable := connect.CodeOf(err) == connect.CodeUnavailable || (errors.As(err, &httpErr) && (httpErr.Status == 503 || httpErr.GRPCCode == int(connect.CodeUnavailable)))
		if query["follow"] != true || !unavailable {
			return err
		}
		query["sinceSeconds"] = int64(1)
		select {
		case <-c.Context().Done():
			return c.Context().Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}
