package commands

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"text/tabwriter"

	notifyapi "github.com/argoproj/notifications-engine/pkg/api"
	"github.com/argoproj/notifications-engine/pkg/services"
	"github.com/cognelis/argocd-cli/native/notify"
	"github.com/spf13/cobra"
	core "k8s.io/api/core/v1"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/yaml"
)

type notificationSource struct {
	cmd  *cobra.Command
	kube func() (adminKube, error)
}

func (s notificationSource) object(file, name, kind string, resource schema.GroupVersionResource) (map[string]any, error) {
	if file == "" {
		k, err := s.kube()
		if err != nil {
			return nil, err
		}
		obj, err := k.namespaced(resource).Get(s.cmd.Context(), name, meta.GetOptions{})
		if err != nil {
			return nil, err
		}
		return obj.Object, nil
	}
	var data []byte
	var err error
	if file == "-" {
		data, err = io.ReadAll(s.cmd.InOrStdin())
	} else {
		data, err = os.ReadFile(file)
	}
	if err != nil {
		return nil, err
	}
	objects, err := nativeManifestDocuments(data)
	if err != nil {
		return nil, err
	}
	for _, obj := range objects {
		u := unstructured.Unstructured{Object: obj}
		if u.GetKind() == kind && (name == "" || u.GetName() == name) && u.GroupVersionKind().Group == resource.Group {
			return obj, nil
		}
	}
	return nil, fmt.Errorf("missing %s %q in %s", kind, name, file)
}

func addNotifications(root *cobra.Command) {
	admin := nativeGroup(root, "admin")
	if old, _, _ := admin.Find([]string{"notifications"}); old != admin {
		admin.RemoveCommand(old)
	}
	parent := &cobra.Command{Use: "notifications", Short: "Evaluate notification triggers and deliver templates"}
	admin.AddCommand(parent)
	cfg := addKubeFlags(parent)
	flags := parent.PersistentFlags()
	flags.String("config-map", "", "Read the notifications ConfigMap from a manifest")
	flags.String("secret", "", "Read the notifications Secret from a manifest (:empty uses an empty Secret)")
	addNotificationRepoFlags(parent)
	for _, group := range []string{"template", "trigger"} {
		sub := &cobra.Command{Use: group, Short: "Manage notification " + group + "s"}
		parent.AddCommand(sub)
		verb := "notify"
		if group == "trigger" {
			verb = "run"
		}
		for _, name := range []string{"get", verb} {
			c := &cobra.Command{Use: name + " NAME APPLICATION", Short: "Evaluate a notification " + group, Args: cobra.ExactArgs(2), Annotations: map[string]string{"product": "true"}}
			if name == "get" {
				c.Use = "get [NAME]"
				c.Args = cobra.MaximumNArgs(1)
				c.Flags().StringP("output", "o", "wide", "Output format (wide, name, yaml or json)")
			}
			if name == "notify" {
				c.Flags().StringArray("recipient", []string{"console:stdout"}, "Destination as service:recipient")
			}
			c.RunE = func(c *cobra.Command, args []string) error {
				src := notificationSource{c, sync.OnceValues(func() (adminKube, error) { return openAdminKube(cfg) })}
				return src.run(group, args)
			}
			sub.AddCommand(c)
		}
	}
}

func (s notificationSource) run(group string, args []string) error {
	c := s.cmd
	cmPath, _ := c.Flags().GetString("config-map")
	obj, err := s.object(cmPath, "argocd-notifications-cm", "ConfigMap", kubeConfigMaps)
	if err != nil {
		return err
	}
	var cm core.ConfigMap
	b, err := yaml.Marshal(obj)
	if err != nil {
		return err
	}
	if err = yaml.Unmarshal(b, &cm); err != nil {
		return err
	}
	var sec core.Secret
	path, _ := c.Flags().GetString("secret")
	if path != ":empty" {
		obj, err := s.object(path, "argocd-notifications-secret", "Secret", kubeSecrets)
		if err != nil {
			return err
		}
		b, err := yaml.Marshal(obj)
		if err != nil {
			return err
		}
		if err = yaml.Unmarshal(b, &sec); err != nil {
			return errors.New("invalid notifications Secret")
		}
		if sec.Data == nil {
			sec.Data = map[string][]byte{}
		}
		for k, v := range sec.StringData {
			sec.Data[k] = []byte(v)
		}
	}
	conf, err := notifyapi.ParseConfig(&cm, &sec)
	if err != nil {
		return errors.New("invalid notifications configuration")
	}
	contextVars := map[string]string{}
	if data := cm.Data["context"]; data != "" {
		if err = yaml.Unmarshal([]byte(data), &contextVars); err != nil {
			return errors.New("invalid notifications context")
		}
	}
	if err = notify.ApplyLegacyConfig(conf, contextVars, &cm, &sec); err != nil {
		return errors.New("invalid legacy notifications configuration")
	}
	if c.Name() == "get" {
		return printNotificationConfig(c, conf, group, args)
	}
	file := ""
	if stat, e := os.Stat(args[1]); e == nil && !stat.IsDir() {
		file = args[1]
	}
	resourceName := args[1]
	if file != "" {
		resourceName = ""
	}
	app, err := s.object(file, resourceName, "Application", kubeApplications)
	if err != nil {
		return err
	}
	project := map[string]any{}
	if ns, _, _ := unstructured.NestedString(app, "metadata", "namespace"); ns != "" {
		name, _, _ := unstructured.NestedString(app, "spec", "project")
		if name == "" {
			name = "default"
		}
		if k, e := s.kube(); e == nil {
			if p, e := k.Resource(kubeProjects).Namespace(ns).Get(c.Context(), name, meta.GetOptions{}); e == nil {
				project = p.Object
			}
		}
	}
	engine, err := notifyapi.NewAPI(*conf, func(obj map[string]any, dest services.Destination) map[string]any {
		ctx := map[string]string{"notificationType": dest.Service}
		maps.Copy(ctx, contextVars)
		return map[string]any{"app": obj, "appProject": project, "context": ctx, "secrets": sec.Data, "strings": map[string]any{"ToLower": strings.ToLower, "ToUpper": strings.ToUpper, "ReplaceAll": strings.ReplaceAll}, "time": notify.TimeExpressions(), "repo": s.repoExpressions(obj)}
	})
	if err != nil {
		return errors.New("could not initialize notification triggers, templates or services")
	}
	if group == "trigger" {
		conditions, ok := conf.Triggers[args[0]]
		if !ok {
			return fmt.Errorf("unknown trigger %q", args[0])
		}
		result, err := engine.RunTrigger(args[0], app)
		if err != nil {
			return fmt.Errorf("evaluate trigger %q: %w", args[0], err)
		}
		w := tabwriter.NewWriter(c.OutOrStdout(), 5, 0, 2, ' ', 0)
		fmt.Fprintln(w, "CONDITION\tRESULT")
		for i, r := range result {
			fmt.Fprintf(w, "%s\t%v\n", conditions[i].When, r.Triggered)
		}
		return w.Flush()
	}
	if _, ok := conf.Templates[args[0]]; !ok {
		return fmt.Errorf("unknown notification template %q", args[0])
	}
	engine.AddNotificationService("console", services.NewConsoleService(c.OutOrStdout()))
	recipients, _ := c.Flags().GetStringArray("recipient")
	for _, recipient := range recipients {
		service, who, _ := strings.Cut(recipient, ":")
		if err := engine.Send(app, []string{args[0]}, services.Destination{Service: service, Recipient: who}); err != nil {
			return fmt.Errorf("could not render or deliver template %q with service %q", args[0], service)
		}
	}
	return nil
}

func printNotificationConfig(c *cobra.Command, cfg *notifyapi.Config, group string, args []string) error {
	mode, _ := c.Flags().GetString("output")
	items := map[string]any{}
	w := tabwriter.NewWriter(c.OutOrStdout(), 5, 0, 2, ' ', 0)
	all := group == "trigger"
	header := "NAME\tPREVIEW"
	if all {
		header = "NAME\tTEMPLATE\tCONDITION"
	}
	if mode == "wide" {
		fmt.Fprintln(w, header)
	}
	names := slices.Sorted(maps.Keys(cfg.Templates))
	if all {
		names = slices.Sorted(maps.Keys(cfg.Triggers))
	}
	for _, name := range names {
		if len(args) > 0 && args[0] != name {
			continue
		}
		if mode == "name" {
			fmt.Fprintln(w, name)
			continue
		}
		if all {
			items[name] = cfg.Triggers[name]
			if mode == "wide" {
				for i, cond := range cfg.Triggers[name] {
					label := name
					if i > 0 {
						label = ""
					}
					fmt.Fprintf(w, "%s\t%s\t%s\n", label, strings.Join(cond.Send, ", "), cond.When)
				}
			}
		} else {
			v := cfg.Templates[name]
			items[name] = v
			if mode == "wide" {
				fmt.Fprintf(w, "%s\t%s\n", name, v.Preview())
			}
		}
	}
	if mode == "wide" || mode == "name" {
		return w.Flush()
	}
	return writeNativeObject(c, items, mode)
}
