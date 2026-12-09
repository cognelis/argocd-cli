package commands

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"

	"github.com/google/shlex"
	"github.com/spf13/cobra"
	"sigs.k8s.io/yaml"
)

func nativeObjectDiff(c *cobra.Command, live, target any) (bool, error) {
	dir, err := os.MkdirTemp("", "argocd-cli-diff-")
	if err != nil {
		return false, err
	}
	defer os.RemoveAll(dir)
	args := []string{"diff"}
	if custom := os.Getenv("KUBECTL_EXTERNAL_DIFF"); custom != "" {
		args, err = shlex.Split(custom)
		if err != nil || len(args) == 0 {
			return false, errors.New("invalid KUBECTL_EXTERNAL_DIFF")
		}
	}
	for i, obj := range []any{live, target} {
		var data []byte
		if obj != nil {
			data, err = yaml.Marshal(obj)
			if err != nil {
				return false, err
			}
		}
		file := filepath.Join(dir, []string{"live.yaml", "target.yaml"}[i])
		if err := os.WriteFile(file, data, 0600); err != nil {
			return false, err
		}
		args = append(args, file)
	}
	command := exec.CommandContext(c.Context(), args[0], args[1:]...)
	command.Stdout = c.OutOrStdout()
	command.Stderr = c.ErrOrStderr()
	err = command.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return true, nil
	}
	return false, err
}

func addAdminReconcileDiff(parent *cobra.Command) {
	c := &cobra.Command{Use: "diff-reconcile-results PATH1 PATH2", Short: "Compare application reconciliation results", Args: cobra.ExactArgs(2), Annotations: map[string]string{"product": "true"}}
	c.RunE = func(c *cobra.Command, args []string) error {
		var results [2]map[string]any
		names := map[string]bool{}
		for i, path := range args {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			report, err := parseManifest(data)
			if err != nil {
				return err
			}
			apps, err := ruleEntries(report, "applications")
			if err != nil {
				return err
			}
			results[i] = map[string]any{}
			for _, v := range apps {
				app, ok := v.(map[string]any)
				if !ok {
					return errors.New("invalid application reconciliation result")
				}
				name, _ := app["name"].(string)
				if name == "" {
					return errors.New("missing application name in reconciliation result")
				}
				names[name] = true
				results[i][name] = app
			}
		}
		for _, name := range slices.Sorted(maps.Keys(names)) {
			fmt.Fprintln(c.OutOrStdout(), name)
			if _, err := nativeObjectDiff(c, results[1][name], results[0][name]); err != nil {
				return err
			}
		}
		return nil
	}
	if old, _, _ := parent.Find([]string{c.Name()}); old != parent {
		parent.RemoveCommand(old)
	}
	parent.AddCommand(c)
}
