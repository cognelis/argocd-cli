package commands

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"unicode"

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

type productInventory struct {
	CredentialStore string        `json:"credentialStore"`
	Current         string        `json:"current"`
	Language        string        `json:"language"`
	Profiles        []productInfo `json:"profiles"`
}

func productFormat(cmd *cobra.Command) string {
	raw, _ := cmd.Flags().GetBool("raw")
	format, _ := cmd.Flags().GetString("output")
	if raw || format == "raw" {
		return "raw"
	}
	if jsonFlag, _ := cmd.Flags().GetBool("json"); jsonFlag {
		return "json"
	}
	if format == "text" || format == "table" {
		return "text"
	}
	if format == "" || format == "auto" {
		if out, ok := cmd.OutOrStdout().(*os.File); ok && term.IsTerminal(int(out.Fd())) {
			return "text"
		}
	}
	return "json"
}

func productOutput(cmd *cobra.Command, data any) error {
	switch productFormat(cmd) {
	case "text":
		var buf bytes.Buffer
		w := tabwriter.NewWriter(&buf, 0, 2, 2, ' ', 0)
		switch v := data.(type) {
		case *productSkillReport:
			v.writeText(w)
		case productInventory:
			v.writeText(w)
		case productDiagnostic:
			v.writeText(w)
		default:
			b, err := json.Marshal(data)
			if err != nil {
				return err
			}
			var fields map[string]any
			if err := json.Unmarshal(b, &fields); err != nil {
				return err
			}
			for _, key := range slices.Sorted(maps.Keys(fields)) {
				fmt.Fprintf(w, "%s\t%s\n", productFieldLabel(key), productCell(fmt.Sprint(fields[key])))
			}
		}
		if err := w.Flush(); err != nil {
			return err
		}
		return productBytes(cmd, buf.Bytes())
	case "json":
		name := strings.TrimPrefix(cmd.CommandPath(), cmd.Root().Name()+" ")
		data = map[string]any{"schemaVersion": "1", "command": strings.ReplaceAll(name, " ", "."), "data": data, "meta": map[string]any{}}
	}
	b, err := json.Marshal(data)
	if err != nil {
		return err
	}
	return productBytes(cmd, append(b, '\n'))
}

func productCell(s string) string {
	if s == "" {
		return "-"
	}
	if strings.ContainsFunc(s, unicode.IsControl) {
		return strconv.Quote(s)
	}
	return s
}

func productFieldLabel(key string) string {
	var label strings.Builder
	for i, r := range key {
		switch {
		case i == 0:
			label.WriteRune(unicode.ToUpper(r))
		case unicode.IsUpper(r):
			label.WriteByte(' ')
			label.WriteRune(unicode.ToLower(r))
		default:
			label.WriteRune(r)
		}
	}
	return label.String()
}

func (v productInventory) writeText(w *tabwriter.Writer) {
	fmt.Fprintf(w, "Current profile\t%s\nCredential store\t%s\nLanguage\t%s\n\n",
		productCell(v.Current), productCell(v.CredentialStore), productCell(v.Language))
	if len(v.Profiles) == 0 {
		fmt.Fprintln(w, "No profiles configured.")
		return
	}
	fmt.Fprintln(w, "NAME\tSTATUS\tSTORE\tEXPIRES AT\tSERVER")
	for _, p := range v.Profiles {
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", productCell(p.Name), productCell(p.Status), productCell(p.Source), productCell(p.ExpiresAt), productCell(p.Server))
	}
}

func (r *productSkillReport) writeText(w *tabwriter.Writer) {
	fmt.Fprintf(w, "Bundled version  %s\n\n", r.Version)
	fmt.Fprintln(w, "TARGET\tSTATUS\tCURRENT FILES\tDIRECTORY")
	var differences bytes.Buffer
	for _, target := range slices.Sorted(maps.Keys(r.Targets)) {
		files := r.Files[target]
		current, missing := 0, 0
		for _, file := range files {
			switch file.State {
			case "current":
				current++
			case "missing":
				missing++
			}
		}
		fmt.Fprintf(w, "%s\t%s\t%d/%d\t%s\n", target, r.Targets[target], current, len(files), productCell(r.Directories[target]))
		if missing == len(files) {
			continue
		}
		for _, file := range files {
			if file.State != "current" {
				fmt.Fprintf(&differences, "%s\t%s\t%s\n", target, file.State, productCell(file.Path))
			}
		}
	}
	if differences.Len() != 0 {
		fmt.Fprintln(w, "\nTARGET\tSTATUS\tFILE")
		fmt.Fprint(w, differences.String())
	}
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
	cmd.Flags().StringP("output", "o", "", "Management output format (auto, text, table, json or raw)")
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
	if cmd.Flags().Lookup("out-file") != nil && productFormat(cmd) == "text" {
		fmt.Fprintf(cmd.ErrOrStderr(), "Error: %s\n", err)
	} else {
		_ = json.NewEncoder(cmd.ErrOrStderr()).Encode(map[string]any{"error": map[string]string{"code": code, "message": err.Error()}})
	}
	return exit
}

type productDiagnostic struct {
	Checked string      `json:"checked"`
	Message string      `json:"message,omitempty"`
	OK      bool        `json:"ok"`
	Profile productInfo `json:"profile"`
}

func (d productDiagnostic) writeText(w *tabwriter.Writer) {
	status := "ok"
	if !d.OK {
		status = "failed"
	}
	fmt.Fprintf(w, "Status\t%s\nCheck\t%s\nProfile\t%s\n", status, d.Checked, productCell(d.Profile.Name))
	if d.Profile.Server != "" {
		fmt.Fprintf(w, "Server\t%s\nCredential status\t%s\n", productCell(d.Profile.Server), productCell(d.Profile.Status))
	}
	if d.Message != "" {
		fmt.Fprintf(w, "Message\t%s\n", productCell(d.Message))
	}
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
	data := productDiagnostic{Profile: info, Checked: "local-config", OK: err == nil}
	if err != nil {
		data.Message = err.Error()
	}
	if outputErr := productOutput(cmd, data); outputErr != nil {
		return outputErr
	}
	return err
}
