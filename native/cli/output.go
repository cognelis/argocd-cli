package commands

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"
	"unicode"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"golang.org/x/term"
)

// Resolve parent aliases even when the configuration has not been created yet.
func exportLocation(path string) (string, error) {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return filepath.Abs(resolved)
	}
	// Split without cleaning ".." across a symlink.
	dir, name := filepath.Split(strings.TrimRight(path, string(filepath.Separator)))
	if dir == "" || name == "" {
		return filepath.Abs(path)
	}
	parent, err := exportLocation(dir)
	if err != nil {
		return "", err
	}
	return filepath.Join(parent, name), nil
}

func checkExportPath(dest string, store productStore, upstream string) error {
	info, err := os.Stat(dest)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if (info != nil && !info.Mode().IsRegular()) || dest == "" || os.IsPathSeparator(dest[len(dest)-1]) {
		return errors.New("--out-file requires a regular file")
	}
	reserved := []string{store.Path, store.Path + ".lock", store.dir()}
	if upstream != "" {
		reserved = append(reserved, upstream, upstream+".lock")
	}
	return checkReservedPaths(dest, reserved, "--out-file conflicts with configuration, lock or profile storage")
}

func checkReservedPaths(dest string, reserved []string, message string) error {
	info, _ := os.Stat(dest)
	output, err := exportLocation(dest)
	if err != nil {
		return err
	}
	for _, path := range reserved {
		other, err := exportLocation(path)
		if err != nil {
			return err
		}
		existing, _ := os.Stat(path)
		if output == other || strings.HasPrefix(output, other+string(filepath.Separator)) ||
			strings.HasPrefix(other, output+string(filepath.Separator)) ||
			(info != nil && existing != nil && os.SameFile(info, existing)) {
			return productUsage(message)
		}
	}
	return nil
}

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
	Current         *string       `json:"current"`
	Language        string        `json:"language"`
	Profiles        []productInfo `json:"profiles"`
}

func productCurrent(name string) *string {
	if name == "" {
		return nil
	}
	return &name
}

func productFormat(flags *pflag.FlagSet, output io.Writer) string {
	raw, _ := flags.GetBool("raw")
	format, _ := flags.GetString("output")
	if raw || format == "raw" {
		return "raw"
	}
	if jsonFlag, _ := flags.GetBool("json"); jsonFlag {
		return "json"
	}
	if format == "text" || format == "table" {
		return "text"
	}
	if format == "" || format == "auto" {
		if out, ok := output.(*os.File); ok && term.IsTerminal(int(out.Fd())) {
			return "text"
		}
	}
	return "json"
}

func productOutput(cmd *cobra.Command, data any) error {
	switch productFormat(cmd.Flags(), cmd.OutOrStdout()) {
	case "text":
		var buf bytes.Buffer
		w := tabwriter.NewWriter(&buf, 0, 2, 2, ' ', 0)
		switch v := data.(type) {
		case skillLocations:
			fmt.Fprintln(w, "TARGET\tDIRECTORY")
			for _, loc := range v {
				fmt.Fprintf(w, "%s\t%s\n", loc.Target, productCell(loc.Path))
			}
		case productSkillReport:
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
				value := ""
				if fields[key] != nil {
					value = fmt.Sprint(fields[key])
				}
				fmt.Fprintf(w, "%s\t%s\n", productFieldLabel(key), productCell(value))
			}
		}
		if err := w.Flush(); err != nil {
			return err
		}
		return productBytes(cmd, buf.Bytes())
	case "json":
		name := strings.TrimPrefix(cmd.CommandPath(), cmd.Root().Name()+" ")
		if name == "skills install" && cmd.Flags().Changed("dry-run") {
			if dry, _ := cmd.Flags().GetBool("dry-run"); dry {
				name = "skills plan"
			}
		}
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
	var current string
	if v.Current != nil {
		current = *v.Current
	}
	fmt.Fprintf(w, "Current profile\t%s\nCredential store\t%s\nLanguage\t%s\n\n",
		productCell(current), productCell(v.CredentialStore), productCell(v.Language))
	if len(v.Profiles) == 0 {
		fmt.Fprintln(w, "No profiles configured.")
		return
	}
	fmt.Fprintln(w, "NAME\tSTATUS\tSTORE\tEXPIRES AT\tSERVER")
	for _, p := range v.Profiles {
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", productCell(p.Name), productCell(p.Status), productCell(p.Source), productCell(p.ExpiresAt), productCell(p.Server))
	}
}

func (r productSkillReport) writeText(w *tabwriter.Writer) {
	fmt.Fprintf(w, "Bundled version  %s\n\n", productVersion)
	fmt.Fprintln(w, "TARGET\tSTATUS\tCURRENT FILES\tDIRECTORY")
	var differences bytes.Buffer
	for _, row := range r {
		target, files := row.Agent, row.Files
		current, missing := 0, 0
		for _, file := range files {
			switch file.State {
			case "current":
				current++
			case "missing":
				missing++
			}
		}
		fmt.Fprintf(w, "%s\t%s\t%d/%d\t%s\n", target, row.Status, current, len(files), productCell(row.Path))
		if row.Notice != "" {
			fmt.Fprintln(w, row.Notice)
		}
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

type productConfigError struct{ error }

func (e productConfigError) Unwrap() error { return e.error }

type productUsageError struct{ error }

func productUsage(s string) error { return productUsageError{errors.New(s)} }

type productOnce struct {
	pflag.Value
	seen              bool
	deferredDuplicate *bool
}

func (v *productOnce) Set(s string) error {
	if v.seen {
		if v.deferredDuplicate == nil {
			return productUsage("option specified multiple times")
		}
		*v.deferredDuplicate = true
	}
	v.seen = true
	return v.Value.Set(s)
}

func productFormatFlags(flags *pflag.FlagSet, formats string) {
	flags.StringP("output", "o", "", formats)
	flags.Bool("json", false, "Emit JSON")
	flags.Bool("raw", false, "Emit only the data")
}

func productOutputFlags(cmd *cobra.Command) {
	productFormatFlags(cmd.Flags(), "Management output format (auto, text, table, json or raw)")
	cmd.Flags().String("out-file", "", "Atomically write output to a regular file")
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

func productErrorCommand(cmd *cobra.Command) bool {
	return cmd == cmd.Root() || cmd.Name() == "help" || cmd.Annotations["product"] == "true" ||
		cmd.Name() == "version"
}

// Recover the requested output and version mode even when Cobra stopped at an invalid option.
func productErrorFlags(cmd *cobra.Command, args []string) *pflag.FlagSet {
	options := pflag.NewFlagSet("error output", pflag.ContinueOnError)
	productFormatFlags(options, "")
	if cmd.Name() == "version" {
		options.Bool("upstream", false, "")
		options.Bool("client", false, "")
	}
	parser := pflag.NewFlagSet("command arguments", pflag.ContinueOnError)
	parser.SetOutput(io.Discard)
	parser.ParseErrorsAllowlist.UnknownFlags = true
	parser.AddFlagSet(cmd.Flags())
	parser.AddFlagSet(options)
	// ParseAll observes values using each real flag's arity without modifying the command.
	_ = parser.ParseAll(args, func(f *pflag.Flag, value string) error {
		if options.Lookup(f.Name) != nil {
			_ = options.Set(f.Name, value)
		}
		return nil
	})
	return options
}

func ProductCommandError(cmd *cobra.Command, err error, args ...string) int {
	var status productExitStatus
	if errors.As(err, &status) {
		return int(status)
	}
	if cmd != nil && cmd.Name() == "diff" && cmd.Annotations["native-action"] == "true" {
		fmt.Fprintln(cmd.ErrOrStderr(), err)
		return 2
	}
	if cmd == nil || !productErrorCommand(cmd) {
		return 0
	}
	var usage productUsageError
	code := "command_failed"
	exit := 1
	var config productConfigError
	if errors.As(err, &config) {
		code = "config"
		exit = 3
	}
	if errors.As(err, &usage) || strings.HasPrefix(err.Error(), "required flag") {
		code = "usage"
		exit = 2
	}
	flags := cmd.Flags()
	if len(args) > 0 && (exit == 2 || cmd.Name() == "version") {
		flags = productErrorFlags(cmd, args)
	}
	if cmd.Name() == "version" && upstreamVersionRequested(flags) {
		return 0
	}
	if productFormat(flags, cmd.OutOrStdout()) == "text" {
		fmt.Fprintf(cmd.ErrOrStderr(), "Error: %s\n", err)
	} else {
		_ = json.NewEncoder(cmd.ErrOrStderr()).Encode(map[string]any{"schemaVersion": "1", "error": map[string]string{"code": code, "message": err.Error()}})
	}
	return exit
}

type productDiagnostic struct {
	Checked string            `json:"checked"`
	Message string            `json:"message,omitempty"`
	OK      bool              `json:"ok"`
	Profile productInfo       `json:"profile"`
	Checks  []diagnosticCheck `json:"checks"`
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
	for _, check := range d.Checks {
		if check.Name == "package" {
			fmt.Fprintf(w, "Package\t%s\n", productCell(check.Message))
		}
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
	status := "ok"
	if err != nil {
		status = "failed"
		data.Message = err.Error()
		err = productConfigError{err}
	}
	skip, _ := cmd.Flags().GetBool("no-update-check")
	data.Checks = []diagnosticCheck{{"local-config", status, data.Message}, releaseDiagnostic(cmd.Context(), skip, &http.Client{Timeout: 5 * time.Second})}
	if outputErr := productOutput(cmd, data); outputErr != nil {
		return outputErr
	}
	return err
}
