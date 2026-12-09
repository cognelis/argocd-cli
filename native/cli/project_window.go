package commands

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
)

func nativeProjectWindows() []nativeAction {
	var actions []nativeAction
	for _, name := range []string{"list", "add", "update", "delete", "enable-manual-sync", "disable-manual-sync", "enable-sync-overrun", "disable-sync-overrun"} {
		c := &cobra.Command{Use: name + " PROJECT ID", Short: "Manage project sync windows", Args: cobra.ExactArgs(2)}
		f := c.Flags()
		if name == "list" || name == "add" {
			c.Use = name + " PROJECT"
			c.Args = cobra.ExactArgs(1)
		}
		switch name {
		case "list":
			f.StringP("output", "o", "wide", "Output format (wide, json or yaml)")
		case "add":
			f.StringP("kind", "k", "", "Window kind (allow or deny)")
			f.Bool("manual-sync", false, "Allow manual synchronization")
			f.Bool("sync-overrun", false, "Allow an ongoing sync to continue")
			f.Bool("use-and-operator", false, "Require all selectors to match")
			fallthrough
		case "update":
			f.String("schedule", "", "Five-field cron schedule")
			f.String("duration", "", "Length of the sync window")
			f.String("time-zone", "UTC", "Time zone of the schedule")
			f.String("description", "", "Window description")
			for _, key := range []string{"applications", "clusters", "namespaces"} {
				f.StringSlice(key, nil, "Matching "+key)
			}
		}
		actions = append(actions, nativeAction{c, operateProjectWindow})
	}
	return actions
}

func operateProjectWindow(c *cobra.Command, args []string, p *profileAPI) error {
	obj, err := loadProjectForUpdate(c, p, args[0])
	if err != nil {
		return err
	}
	spec := obj["spec"].(map[string]any)
	windows, err := ruleEntries(spec, "syncWindows")
	if err != nil {
		return err
	}
	if c.Name() == "list" {
		return displayProjectWindows(c, p, args[0], windows)
	}
	window := map[string]any{}
	index := -1
	if len(args) == 2 {
		index, err = strconv.Atoi(args[1])
		if err != nil {
			return err
		}
		if index < 0 || index >= len(windows) {
			return fmt.Errorf("window with id %d not found", index)
		}
		var ok bool
		window, ok = windows[index].(map[string]any)
		if !ok {
			return errors.New("invalid project sync window")
		}
	}
	switch name := c.Name(); name {
	case "delete":
		yes, err := confirmAction(c, "Are you sure you want to delete the sync window? [y/n] ")
		if err != nil {
			return err
		}
		if !yes {
			fmt.Fprintln(c.OutOrStdout(), "The command to delete the sync window was cancelled")
			return nil
		}
		spec["syncWindows"] = slices.Delete(windows, index, index+1)
	case "add", "update":
		f := c.Flags()
		if name == "add" {
			kind, _ := f.GetString("kind")
			if kind != "allow" && kind != "deny" {
				return errors.New("--kind must be allow or deny")
			}
			window["kind"] = kind
			for flag, key := range map[string]string{"manual-sync": "manualSync", "sync-overrun": "syncOverrun", "use-and-operator": "andOperator"} {
				window[key], _ = f.GetBool(flag)
			}
			spec["syncWindows"] = append(windows, window)
		}
		changed := false
		for _, key := range []string{"schedule", "duration", "description", "time-zone"} {
			if !f.Changed(key) {
				continue
			}
			v, _ := f.GetString(key)
			if key == "time-zone" {
				key = "timeZone"
			}
			if key == "description" || v != "" {
				window[key] = v
				changed = true
			}
		}
		for _, key := range []string{"applications", "clusters", "namespaces"} {
			if f.Changed(key) {
				window[key], _ = f.GetStringSlice(key)
				changed = true
			}
		}
		if name == "update" && !changed {
			return errors.New("specify a field to update")
		}
		if window["timeZone"] == nil {
			window["timeZone"] = "UTC"
		}
		if schedule, _ := window["schedule"].(string); schedule == "" {
			return errors.New("specify a cron schedule")
		}
		d, _ := window["duration"].(string)
		if _, err := time.ParseDuration(d); err != nil {
			return err
		}
		if desc, _ := window["description"].(string); len(desc) > 255 {
			return errors.New("description must not exceed 255 characters")
		}
		// The project service validates the cron expression and timezone before persisting an update.
	default:
		field := "manualSync"
		if strings.HasSuffix(name, "-sync-overrun") {
			field = "syncOverrun"
		}
		window[field] = strings.HasPrefix(name, "enable-")
	}
	return p.client.Invoke(c.Context(), projectService+"Update", p.token, map[string]any{"project": obj}, nil)
}

func displayProjectWindows(c *cobra.Command, p *profileAPI, name string, windows []any) error {
	format, _ := c.Flags().GetString("output")
	switch format {
	case "json", "yaml":
		if windows == nil {
			windows = []any{}
		}
		return writeNativeObject(c, windows, format)
	case "", "wide":
	default:
		return fmt.Errorf("unknown output format: %s", format)
	}
	var active struct{ Windows []any }
	if len(windows) > 0 {
		if err := p.client.Invoke(c.Context(), projectService+"GetSyncWindowsState", p.token, map[string]string{"name": name}, &active); err != nil {
			return err
		}
	}
	w := tabwriter.NewWriter(c.OutOrStdout(), 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "ID\tSTATUS\tKIND\tSCHEDULE\tDURATION\tAPPLICATIONS\tNAMESPACES\tCLUSTERS\tMANUALSYNC\tSYNCOVERRUN\tTIMEZONE\tUSEANDOPERATOR")
	for i, entry := range windows {
		window, ok := entry.(map[string]any)
		if !ok {
			return errors.New("invalid project sync window")
		}
		state := "Inactive"
		if slices.ContainsFunc(active.Windows, func(v any) bool { return reflect.DeepEqual(entry, v) }) {
			state = "Active"
		}
		list := func(key string) string {
			values, _ := window[key].([]any)
			var result []string
			for _, v := range values {
				if s, ok := v.(string); ok {
					result = append(result, s)
				}
			}
			if len(result) == 0 {
				return "-"
			}
			return strings.Join(result, ",")
		}
		enabled := func(key string) string {
			if window[key] == true {
				return "Enabled"
			}
			return "Disabled"
		}
		zone, _ := window["timeZone"].(string)
		fmt.Fprintf(w, "%d\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", i, state, window["kind"], window["schedule"], window["duration"], list("applications"), list("namespaces"), list("clusters"), enabled("manualSync"), enabled("syncOverrun"), zone, enabled("andOperator"))
	}
	return w.Flush()
}
