package commands

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"reflect"
	"slices"
	"strings"
	"time"

	"connectrpc.com/connect"
	"github.com/spf13/cobra"
	"golang.org/x/term"
	"sigs.k8s.io/yaml"
)

func nativeEditCommand(project bool) nativeAction {
	resource := "application"
	if project {
		resource = "project"
	}
	c := &cobra.Command{Use: "edit NAME", Short: "Edit the " + resource + " spec", Args: cobra.ExactArgs(1)}
	if !project {
		c.Flags().StringP("app-namespace", "N", "", "Namespace of the application")
	}
	return nativeAction{c, func(c *cobra.Command, args []string, p *profileAPI) error {
		q := applicationQuery(c, args[0])
		var obj map[string]any
		var err error
		if project {
			obj, err = loadProjectForUpdate(c, p, args[0])
		} else {
			obj, err = loadNativeApp(c, p, q)
		}
		if err != nil {
			return err
		}
		return editNativeSpec(c, obj["spec"], func(spec map[string]any) error {
			if project {
				obj["spec"] = spec
				return p.client.Invoke(c.Context(), projectService+"Update", p.token, map[string]any{"project": obj}, nil)
			}
			return p.client.Invoke(c.Context(), applicationService+"UpdateSpec", p.token, map[string]any{"name": q["name"], "appNamespace": q["appNamespace"], "validate": false, "spec": spec}, nil)
		})
	}}
}
func loadNativeApp(c *cobra.Command, p *profileAPI, q map[string]string) (map[string]any, error) {
	var obj map[string]any
	if err := p.client.Invoke(c.Context(), applicationService+"Get", p.token, q, &obj); err != nil {
		return nil, err
	}
	meta, _ := obj["metadata"].(map[string]any)
	if meta["name"] != q["name"] || q["appNamespace"] != "" && meta["namespace"] != q["appNamespace"] {
		return nil, errors.New("unexpected application in server response")
	}
	if _, ok := obj["spec"].(map[string]any); !ok {
		return nil, errors.New("invalid application spec")
	}
	return obj, nil
}
func editNativeSpec(c *cobra.Command, original any, save func(map[string]any) error) error {
	editor := strings.Fields(os.Getenv("EDITOR"))
	if len(editor) == 0 {
		file, ok := c.InOrStdin().(*os.File)
		if !ok || !term.IsTerminal(int(file.Fd())) {
			return errors.New("set EDITOR or run edit in a terminal")
		}
		editor = []string{"vi"}
	}
	current, err := yaml.Marshal(original)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp("", "argocd-cli-*-edit.yaml")
	if err != nil {
		return err
	}
	path := f.Name()
	defer os.Remove(path)
	if err := f.Close(); err != nil {
		return err
	}
	for {
		if err := os.WriteFile(path, current, 0600); err != nil {
			return err
		}
		edit := exec.CommandContext(c.Context(), editor[0], append(slices.Clone(editor[1:]), path)...)
		edit.Stdin, edit.Stdout, edit.Stderr = c.InOrStdin(), c.OutOrStdout(), c.ErrOrStderr()
		if err := edit.Run(); err != nil {
			return fmt.Errorf("editor: %w", err)
		}
		updated, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if len(bytes.TrimSpace(updated)) == 0 || bytes.Equal(current, updated) {
			return errors.New("edit cancelled, no changes were saved")
		}
		spec, err := parseManifest(updated)
		if err == nil {
			if reflect.DeepEqual(original, spec) {
				return errors.New("edit cancelled, the specification is unchanged")
			}
			err = save(spec)
			if err == nil || !hasAPIStatus(err, connect.CodeInvalidArgument, 400) {
				return err
			}
		}
		current = append([]byte("# "+strings.ReplaceAll(err.Error(), "\n", "\n# ")+"\n"), updated...)
	}
}
func nativeAppEdits() []nativeAction {
	remove := &cobra.Command{Use: "remove-source APPNAME", Short: "Remove a source from a multi-source application", Args: cobra.ExactArgs(1)}
	remove.Flags().Int("source-position", -1, "One-based source position")
	remove.Flags().String("source-name", "", "Name of the source")
	approve := &cobra.Command{Use: "confirm-deletion APPNAME", Short: "Approve pending resource deletions", Args: cobra.ExactArgs(1)}
	for _, c := range []*cobra.Command{remove, approve} {
		c.Flags().StringP("app-namespace", "N", "", "Namespace of the application")
	}
	return []nativeAction{nativeEditCommand(false), {remove, updateAppSourceOrApproval}, {approve, updateAppSourceOrApproval}}
}
func updateAppSourceOrApproval(c *cobra.Command, args []string, p *profileAPI) error {
	q := applicationQuery(c, args[0])
	obj, err := loadNativeApp(c, p, q)
	if err != nil {
		return err
	}
	spec := obj["spec"].(map[string]any)
	if c.Name() == "remove-source" {
		sources, ok := spec["sources"].([]any)
		if !ok || len(sources) < 2 {
			return errors.New("the application must retain at least one source")
		}
		f := c.Flags()
		pos, _ := f.GetInt("source-position")
		name, _ := f.GetString("source-name")
		if name != "" {
			if f.Changed("source-position") {
				return errors.New("choose one of --source-name and --source-position")
			}
			pos = slices.IndexFunc(sources, func(value any) bool { s, _ := value.(map[string]any); return s["name"] == name }) + 1
		}
		if pos <= 0 || pos > len(sources) {
			return errors.New("select a valid source name or position")
		}
		yes, err := confirmAction(c, "Are you sure you want to delete the source? [y/n] ")
		if err != nil {
			return err
		}
		if !yes {
			fmt.Fprintln(c.OutOrStdout(), "The command to delete the source was cancelled")
			return nil
		}
		spec["sources"] = slices.Delete(sources, pos-1, pos)
		err = p.client.Invoke(c.Context(), applicationService+"UpdateSpec", p.token, map[string]any{"name": q["name"], "appNamespace": q["appNamespace"], "spec": spec}, nil)
	} else {
		meta := obj["metadata"].(map[string]any)
		annotations, ok := meta["annotations"].(map[string]any)
		if !ok {
			if meta["annotations"] != nil {
				return errors.New("invalid application annotations")
			}
			annotations = map[string]any{}
			meta["annotations"] = annotations
		}
		annotations["argocd.argoproj.io/deletion-approved"] = time.Now().UTC().Format(time.RFC3339)
		project, _ := spec["project"].(string)
		err = p.client.Invoke(c.Context(), applicationService+"Update", p.token, map[string]any{"application": obj, "validate": false, "project": project}, nil)
	}
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(c.OutOrStdout(), "Application '%s' updated successfully\n", q["name"])
	return err
}
