package commands

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"github.com/gobwas/glob"
	"github.com/spf13/cobra"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	kyaml "k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/yaml"
)

var backupTypes = []struct {
	kind     string
	resource schema.GroupVersionResource
}{
	{"ConfigMap", kubeConfigMaps}, {"Secret", kubeSecrets}, {"AppProject", kubeProjects}, {"Application", kubeApplications},
	{"ApplicationSet", schema.GroupVersionResource{Group: "argoproj.io", Version: "v1alpha1", Resource: "applicationsets"}},
}

func addAdminBackup(parent *cobra.Command) {
	for _, name := range []string{"export", "import"} {
		c := &cobra.Command{Use: name, Short: "Export Argo CD configuration and applications", Args: cobra.NoArgs}
		f := c.Flags()
		f.StringSlice("application-namespaces", nil, "Additional namespaces to include for applications")
		f.StringSlice("applicationset-namespaces", nil, "Additional namespaces to include for ApplicationSets")
		if name == "export" {
			f.StringP("out", "o", "-", "Output file, or - for stdout")
		} else {
			c.Use = "import FILE"
			c.Short = "Restore Argo CD configuration and applications"
			c.Args = cobra.ExactArgs(1)
			f.Bool("dry-run", false, "Preview the restore")
			f.Bool("prune", false, "Remove managed resources missing from the backup")
			f.Bool("ignore-tracking", false, "Preserve existing tracking labels and annotations")
			f.Bool("override-on-conflict", false, "Retry updates on resource version conflicts")
			f.Bool("verbose", false, "Show unchanged resources")
			f.Bool("stop-operation", false, "Clear running operations on restored applications")
			f.String("skip-resources-with-label", "", "Skip resources with the specified label (key=value)")
			c.PersistentFlags().Bool("prompts-enabled", false, "Prompt before pruning resources")
		}
		addAdminKubeOperation(parent, c, runAdminBackup)
	}
}

func backupScopes(c *cobra.Command, k adminKube) (map[string][]func(string) bool, error) {
	scopes := map[string][]func(string) bool{}
	var defaults map[string]string
	for _, entry := range []struct{ kind, flag, key string }{{"Application", "application-namespaces", "application.namespaces"}, {"ApplicationSet", "applicationset-namespaces", "applicationsetcontroller.namespaces"}} {
		patterns, _ := c.Flags().GetStringSlice(entry.flag)
		if len(patterns) == 0 {
			if defaults == nil {
				cm, err := k.namespaced(kubeConfigMaps).Get(c.Context(), "argocd-cmd-params-cm", meta.GetOptions{})
				defaults = map[string]string{}
				if err == nil {
					data, _, err := unstructured.NestedStringMap(cm.Object, "data")
					if err != nil {
						return nil, err
					}
					for k, v := range data {
						defaults[k] = v
					}
				} else if !apierrors.IsNotFound(err) {
					return nil, err
				}
			}
			patterns = strings.Split(defaults[entry.key], ",")
		}
		for _, v := range patterns {
			v = strings.TrimSpace(v)
			if v == "" {
				continue
			}
			if len(v) > 1 && strings.HasPrefix(v, "/") && strings.HasSuffix(v, "/") {
				re, err := regexp.Compile(v[1 : len(v)-1])
				if err != nil {
					return nil, err
				}
				scopes[entry.kind] = append(scopes[entry.kind], re.MatchString)
			} else {
				g, err := glob.Compile(v)
				if err != nil {
					return nil, err
				}
				scopes[entry.kind] = append(scopes[entry.kind], g.Match)
			}
		}
	}
	return scopes, nil
}
func backupNamespaceAllowed(ns, control string, matches []func(string) bool) bool {
	if ns == control {
		return true
	}
	for _, match := range matches {
		if match(ns) {
			return true
		}
	}
	return false
}
func backupManaged(obj *unstructured.Unstructured) bool {
	switch obj.GetKind() {
	case "Secret":
		_, typed := obj.GetLabels()["argocd.argoproj.io/secret-type"]
		return obj.GetName() == "argocd-secret" || typed || obj.GetAnnotations()["managed-by"] == "argocd.argoproj.io"
	case "ConfigMap":
		return slices.Contains([]string{"argocd-cm", "argocd-rbac-cm", "argocd-ssh-known-hosts-cm", "argocd-tls-certs-cm"}, obj.GetName())
	}
	return true
}
func backupID(obj *unstructured.Unstructured) string {
	return path.Join(obj.GetKind(), obj.GetNamespace(), obj.GetName())
}
func runAdminBackup(c *cobra.Command, args []string, k adminKube) error {
	scopes, err := backupScopes(c, k)
	if err != nil {
		return err
	}
	var objects []*unstructured.Unstructured
	live := map[string]*unstructured.Unstructured{}
	for _, t := range backupTypes {
		ns := k.namespace
		if len(scopes[t.kind]) > 0 {
			ns = ""
		}
		items, err := listKubeResources(c.Context(), k.Resource(t.resource).Namespace(ns), "")
		if err != nil {
			if t.kind == "ApplicationSet" && (apierrors.IsForbidden(err) || apierrors.IsNotFound(err)) {
				continue
			}
			return err
		}
		slices.SortFunc(items, func(a, b unstructured.Unstructured) int { return strings.Compare(backupID(&a), backupID(&b)) })
		for i := range items {
			obj := &items[i]
			if !backupManaged(obj) || !backupNamespaceAllowed(obj.GetNamespace(), k.namespace, scopes[t.kind]) {
				continue
			}
			live[backupID(obj)] = obj
			objects = append(objects, obj)
		}
	}
	if c.Name() == "export" {
		var buf bytes.Buffer
		for _, obj := range objects {
			name, ns, labels, annotations, finalizers := obj.GetName(), obj.GetNamespace(), obj.GetLabels(), obj.GetAnnotations(), obj.GetFinalizers()
			delete(obj.Object, "metadata")
			obj.SetName(name)
			if len(labels) > 0 {
				obj.SetLabels(labels)
			}
			if len(annotations) > 0 {
				obj.SetAnnotations(annotations)
			}
			if len(finalizers) > 0 {
				obj.SetFinalizers(finalizers)
			}
			if ns != k.namespace {
				obj.SetNamespace(ns)
			}
			data, err := yaml.Marshal(obj.Object)
			if err != nil {
				return err
			}
			buf.Write(data)
			buf.WriteString("---\n")
		}
		out, _ := c.Flags().GetString("out")
		if out != "-" {
			return productWrite(out, buf.Bytes())
		}
		_, err := buf.WriteTo(c.OutOrStdout())
		return err
	}
	input := c.InOrStdin()
	if args[0] != "-" {
		file, err := os.Open(args[0])
		if err != nil {
			return err
		}
		defer file.Close()
		input = file
	}
	var wanted []*unstructured.Unstructured
	kinds := map[string]schema.GroupVersionResource{}
	for _, t := range backupTypes {
		kinds[t.kind] = t.resource
	}
	seen := map[string]bool{}
	dec := kyaml.NewYAMLOrJSONDecoder(input, 4096)
	for {
		obj := new(unstructured.Unstructured)
		var raw json.RawMessage
		if err := dec.Decode(&raw); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return errors.New("invalid backup document")
		}
		if len(raw) == 0 || string(raw) == "null" {
			continue
		}
		// Unstructured's decoder preserves int64 fields in custom resources.
		if err := obj.UnmarshalJSON(raw); err != nil {
			return errors.New("invalid Kubernetes resource in backup")
		}
		r, ok := kinds[obj.GetKind()]
		if !ok || obj.GetAPIVersion() != r.GroupVersion().String() || obj.GetName() == "" {
			return errors.New("unsupported or unnamed resource in backup")
		}
		if obj.GetNamespace() == "" {
			obj.SetNamespace(k.namespace)
		}
		id := backupID(obj)
		if seen[id] {
			return fmt.Errorf("duplicate backup entry %s", id)
		}
		seen[id] = true
		if (obj.GetKind() == "Application" || obj.GetKind() == "ApplicationSet") && !backupNamespaceAllowed(obj.GetNamespace(), k.namespace, scopes[obj.GetKind()]) {
			continue
		}
		wanted = append(wanted, obj)
	}
	if prune, _ := c.Flags().GetBool("prune"); prune && len(wanted) == 0 {
		return errors.New("cannot prune from a backup with no resources in scope")
	}
	return restoreAdminBackup(c, k, kinds, objects, live, wanted)
}

func restoreAdminBackup(c *cobra.Command, k adminKube, kinds map[string]schema.GroupVersionResource, objects []*unstructured.Unstructured, live map[string]*unstructured.Unstructured, wanted []*unstructured.Unstructured) error {
	flag := func(key string) bool { v, _ := c.Flags().GetBool(key); return v }
	skip, _ := c.Flags().GetString("skip-resources-with-label")
	lk, lv, ok := strings.Cut(skip, "=")
	if skip != "" && (!ok || lk == "" || lv == "") {
		return errors.New("--skip-resources-with-label requires key=value")
	}
	skipped := func(obj *unstructured.Unstructured) bool { return skip != "" && obj.GetLabels()[lk] == lv }
	dry := flag("dry-run")
	suffix := ""
	if dry {
		suffix = " (dry run)"
	}
	report := func(obj *unstructured.Unstructured, act string) {
		fmt.Fprintf(c.OutOrStdout(), "%s %s%s\n", backupID(obj), act, suffix)
	}
	for _, obj := range wanted {
		id := backupID(obj)
		old := live[id]
		delete(live, id)
		if skipped(obj) {
			report(obj, "skipped")
			continue
		}
		client := k.Resource(kinds[obj.GetKind()]).Namespace(obj.GetNamespace())
		if old == nil {
			if !dry {
				if _, err := client.Create(c.Context(), obj, meta.CreateOptions{}); err != nil {
					return err
				}
			}
			report(obj, "created")
			continue
		}
		var changed bool
		update := func() error {
			next := mergeBackupResource(obj, old, flag("stop-operation"), flag("ignore-tracking"))
			changed = !backupEquivalent(old, next)
			if !changed || dry {
				return nil
			}
			_, err := client.Update(c.Context(), next, meta.UpdateOptions{})
			return err
		}
		err := update()
		if apierrors.IsConflict(err) && flag("override-on-conflict") {
			err = retry.RetryOnConflict(retry.DefaultRetry, func() error {
				current, err := client.Get(c.Context(), obj.GetName(), meta.GetOptions{})
				if err != nil {
					return err
				}
				old = current
				return update()
			})
		}
		if err != nil {
			return err
		}
		if changed {
			report(obj, "updated")
		} else if flag("verbose") {
			report(obj, "unchanged")
		}
	}
	for _, obj := range objects {
		if live[backupID(obj)] == nil {
			continue
		}
		if skipped(obj) {
			report(obj, "skipped")
			continue
		}
		if !flag("prune") {
			report(obj, "needs pruning")
			continue
		}
		if !dry {
			if flag("prompts-enabled") {
				yes, err := askConfirmation(c, "Prune "+backupID(obj)+"? [y/n] ")
				if err != nil {
					return err
				}
				if !yes {
					report(obj, "retained")
					continue
				}
			}
			client := k.Resource(kinds[obj.GetKind()]).Namespace(obj.GetNamespace())
			if obj.GetKind() == "Application" && len(obj.GetFinalizers()) > 0 {
				obj = obj.DeepCopy()
				obj.SetFinalizers(nil)
				var err error
				obj, err = client.Update(c.Context(), obj, meta.UpdateOptions{})
				if apierrors.IsNotFound(err) {
					continue
				}
				if err != nil {
					return err
				}
			}
			uid, rv := obj.GetUID(), obj.GetResourceVersion()
			opts := meta.DeleteOptions{Preconditions: &meta.Preconditions{UID: &uid, ResourceVersion: &rv}}
			if err := client.Delete(c.Context(), obj.GetName(), opts); err != nil && !apierrors.IsNotFound(err) {
				return err
			}
		}
		report(obj, "pruned")
	}
	return nil
}

func mergeBackupResource(obj, old *unstructured.Unstructured, stop, keepTracking bool) *unstructured.Unstructured {
	next := old.DeepCopy()
	l, a := obj.GetLabels(), obj.GetAnnotations()
	if keepTracking {
		const label = "app.kubernetes.io/instance"
		const annotation = "argocd.argoproj.io/tracking-id"
		if _, ok := l[label]; ok {
			if v, ok := old.GetLabels()[label]; ok {
				l[label] = v
			}
		}
		if _, ok := a[annotation]; ok {
			if v, ok := old.GetAnnotations()[annotation]; ok {
				a[annotation] = v
			}
		}
	}
	next.SetLabels(l)
	next.SetAnnotations(a)
	next.SetFinalizers(obj.GetFinalizers())
	field := "spec"
	if obj.GetKind() == "Secret" || obj.GetKind() == "ConfigMap" {
		field = "data"
	}
	if v, exists := obj.Object[field]; exists {
		next.Object[field] = v
	} else {
		delete(next.Object, field)
	}
	if obj.GetKind() == "Application" {
		if v, ok := obj.Object["status"]; ok {
			next.Object["status"] = v
		}
		if stop {
			delete(next.Object, "operation")
		}
	}
	return next
}

func backupEquivalent(a, b *unstructured.Unstructured) bool {
	equalView := func(o *unstructured.Unstructured) map[string]any {
		n := o.DeepCopy()
		ann := n.GetAnnotations()
		delete(ann, "kubectl.kubernetes.io/last-applied-configuration")
		n.SetAnnotations(ann)
		if n.GetKind() == "Application" {
			unstructured.RemoveNestedField(n.Object, "status", "reconciledAt")
			unstructured.RemoveNestedField(n.Object, "status", "observedAt")
		}
		return n.Object
	}
	return reflect.DeepEqual(equalView(a), equalView(b))
}
