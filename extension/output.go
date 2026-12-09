package commands

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/spf13/cobra"
)

func productOutput(cmd *cobra.Command, data any) error {
	raw, _ := cmd.Flags().GetBool("raw")
	var value any = data
	if !raw {
		name := strings.TrimPrefix(cmd.CommandPath(), cmd.Root().Name() + " ")
		value = map[string]any{
			"schemaVersion": "1",
			"command": strings.ReplaceAll(name, " ", "."),
			"data": data,
			"meta": map[string]any{},
		}
	}
	body, err := json.Marshal(value)
	if err != nil {
		return err
	}
	body = append(body, '\n')
	path, _ := cmd.Flags().GetString("out-file")
	if path != "" {
		return productWrite(path, body)
	}
	_, err = cmd.OutOrStdout().Write(body)
	return err
}

func productOutputFlags(cmd *cobra.Command) {
	cmd.Flags().StringP("output", "o", "json", "Output format (json)")
	cmd.Flags().Bool("raw", false, "Emit only the data")
	cmd.Flags().String("out-file", "", "Atomically write output to a file")
	oldRun := cmd.RunE
	cmd.RunE = func(c *cobra.Command, args []string) error {
		format, _ := c.Flags().GetString("output")
		if format != "json" {
			return errors.New("supported management output: json")
		}
		return oldRun(c, args)
	}
}

func productDoctor(cmd *cobra.Command, store productStore, profile string) error {
	if profile == "" {
		var err error
		profile, err = store.current()
		if err != nil {
			return err
		}
	}
	if profile == "" {
		return errors.New("no profile selected")
	}
	info, err := store.info(profile)
	if err != nil {
		return err
	}
	if err := productOutput(cmd, map[string]any{"profile": info, "checked": "local-config"}); err != nil {
		return err
	}
	if info.Status == "expired" || info.Status == "missing" {
		return fmt.Errorf("credential %s for %s", info.Status, info.Name)
	}
	return nil
}
