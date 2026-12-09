package commands

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"golang.org/x/term"
)

func productBytes(cmd *cobra.Command, b []byte) error {
	path, _ := cmd.Flags().GetString("out-file")
	if path != "" {
		return productWrite(path, b)
	}
	_, err := cmd.OutOrStdout().Write(b)
	return err
}
func productOutput(cmd *cobra.Command, data any) error {
	raw, _ := cmd.Flags().GetBool("raw")
	format, _ := cmd.Flags().GetString("output")
	forceJSON, _ := cmd.Flags().GetBool("json")
	var value any = data
	if !raw && format != "raw" {
		if format == "text" || format == "table" || ((format == "" || format == "auto") && !forceJSON && term.IsTerminal(int(os.Stdout.Fd()))) {
			b, err := json.Marshal(data)
			if err != nil {
				return err
			}
			var obj map[string]any
			if err := json.Unmarshal(b, &obj); err != nil {
				return err
			}
			var buf bytes.Buffer
			w := tabwriter.NewWriter(&buf, 0, 2, 2, ' ', 0)
			keys := make([]string, 0, len(obj))
			for k := range obj {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				if k == "profiles" {
					fmt.Fprintln(w, "NAME\tSERVER\tCREDENTIAL")
					for _, row := range obj[k].([]any) {
						p := row.(map[string]any)
						fmt.Fprintf(w, "%v\t%v\t%v\n", p["name"], p["server"], p["status"])
					}
				} else {
					fmt.Fprintf(w, "%s\t%v\n", k, obj[k])
				}
			}
			if err := w.Flush(); err != nil {
				return err
			}
			return productBytes(cmd, buf.Bytes())
		}
		name := strings.TrimPrefix(cmd.CommandPath(), cmd.Root().Name()+" ")
		value = map[string]any{"schemaVersion": "1", "command": strings.ReplaceAll(name, " ", "."), "data": data, "meta": map[string]any{}}
	}
	b, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return productBytes(cmd, append(b, '\n'))
}

type productUsageError struct{ error }

func productUsage(s string) error { return productUsageError{errors.New(s)} }

type productOnce struct {
	pflag.Value
	seen bool
}

func (v *productOnce) Set(s string) error {
	if v.seen {
		return productUsage("option specified multiple times")
	}
	v.seen = true
	return v.Value.Set(s)
}
func productOutputFlags(cmd *cobra.Command) {
	cmd.Flags().StringP("output", "o", "", "Management output format (json, text or raw)")
	cmd.Flags().Bool("json", false, "Emit JSON")
	cmd.Flags().Bool("raw", false, "Emit only the data")
	cmd.Flags().String("out-file", "", "Atomically write output to a file")
	run := cmd.RunE
	cmd.RunE = func(c *cobra.Command, args []string) error {
		if c.Flags().Changed("out-file") {
			path, _ := c.Flags().GetString("out-file")
			if path == "" {
				return productUsage("--out-file requires a path")
			}
		}
		format, _ := c.Flags().GetString("output")
		switch format {
		case "", "auto", "json", "raw", "text", "table":
		default:
			return productUsage("supported management output: auto, json, text, table, raw")
		}
		return run(c, args)
	}
}

type productExitStatus int

func (e productExitStatus) Error() string { return fmt.Sprintf("command exited with status %d", e) }

func ProductCommandError(cmd *cobra.Command, err error) int {
	var status productExitStatus
	if errors.As(err, &status) {
		return int(status)
	}
	if cmd != nil && cmd.Name() == "diff" && cmd.Annotations["native-action"] == "true" {
		fmt.Fprintln(cmd.ErrOrStderr(), err)
		return 2
	}
	if cmd == nil || cmd.Annotations["product"] != "true" {
		return 0
	}
	code := "command_failed"
	exit := 1
	var usage productUsageError
	if errors.As(err, &usage) || strings.HasPrefix(err.Error(), "required flag") {
		code = "usage"
		exit = 2
	}
	_ = json.NewEncoder(os.Stderr).Encode(map[string]any{"error": map[string]string{"code": code, "message": err.Error()}})
	return exit
}
func productDoctor(cmd *cobra.Command, store productStore, profile string) error {
	var err error
	if profile == "" {
		profile, err = store.current()
	}
	var info productInfo
	if err == nil {
		if profile == "" {
			err = errors.New("no profile selected")
		} else {
			info, err = store.info(profile)
		}
	}
	if err == nil && !info.AutoRenew && (info.Status == "missing" || info.Status == "expired") {
		err = fmt.Errorf("credential %s for %s", info.Status, info.Name)
	}
	data := map[string]any{"profile": info, "checked": "local-config", "ok": err == nil}
	if err != nil {
		data["message"] = err.Error()
	}
	if outputErr := productOutput(cmd, data); outputErr != nil {
		return outputErr
	}
	return err
}
