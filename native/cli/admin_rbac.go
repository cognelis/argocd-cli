package commands

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/cognelis/argocd-cli/native/rbac"
	"github.com/spf13/cobra"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/yaml"
)

func addAdminRBAC(root *cobra.Command) {
	parent := nativeGroup(root, "admin settings rbac")
	for _, name := range []string{"validate", "can"} {
		c := &cobra.Command{Use: "validate", Short: "Validate an Argo CD RBAC policy", Args: cobra.NoArgs, Annotations: map[string]string{"product": "true"}}
		cfg := addKubeFlags(c)
		f := c.Flags()
		f.String("policy-file", "", "Read a CSV policy or a Kubernetes ConfigMap from a file")
		if name == "can" {
			c.Use = "can ROLE/SUBJECT ACTION RESOURCE [SUB-RESOURCE]"
			c.Short = "Check an Argo CD permission"
			c.Args = cobra.RangeArgs(3, 4)
			f.String("default-role", "", "Default role for every subject")
			f.Bool("use-builtin-policy", true, "Include the built-in Argo CD policy")
			f.Bool("strict", true, "Validate resource and action names")
			f.BoolP("quiet", "q", false, "Only return an exit status")
		} else {
			f.String("namespace", "", "Namespace containing argocd-rbac-cm")
		}
		c.RunE = func(c *cobra.Command, args []string) error { return runAdminRBAC(c, args, cfg) }
		if old, _, _ := parent.Find([]string{name}); old != parent {
			parent.RemoveCommand(old)
		}
		parent.AddCommand(c)
	}
}

func runAdminRBAC(c *cobra.Command, args []string, cfg clientcmd.ClientConfig) error {
	f := c.Flags()
	file, _ := f.GetString("policy-file")
	ns, _ := f.GetString("namespace")
	hasNamespace := f.Changed("namespace") && ns != ""
	if (file != "") == hasNamespace {
		return errors.New("provide exactly one of --policy-file or --namespace")
	}
	var policy string
	var data map[string]string
	if file != "" {
		b, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		var cm struct {
			Kind string
			Data map[string]string
		}
		if err := yaml.Unmarshal(b, &cm); err == nil && (cm.Data != nil || cm.Kind == "ConfigMap") {
			data = cm.Data
		} else {
			policy = string(b)
		}
	} else {
		conf, err := cfg.ClientConfig()
		if err != nil {
			return err
		}
		k, err := dynamic.NewForConfig(conf)
		if err != nil {
			return err
		}
		cm, err := k.Resource(kubeConfigMaps).Namespace(ns).Get(c.Context(), "argocd-rbac-cm", meta.GetOptions{})
		if err != nil {
			return err
		}
		data, _, err = unstructured.NestedStringMap(cm.Object, "data")
		if err != nil {
			return err
		}
	}
	if data != nil {
		parts := []string{data["policy.csv"]}
		for _, k := range slices.Sorted(maps.Keys(data)) {
			if k != "policy.csv" && strings.HasPrefix(k, "policy.") && strings.HasSuffix(k, ".csv") {
				parts = append(parts, data[k])
			}
		}
		policy = strings.Join(parts, "\n")
	}
	builtin, _ := f.GetBool("use-builtin-policy")
	e, err := rbac.Load(policy, data["policy.matchMode"], builtin)
	if err != nil {
		return err
	}
	if c.Name() == "validate" {
		if strings.TrimSpace(policy) == "" {
			return errors.New("RBAC policy is empty")
		}
		_, err := fmt.Fprintln(c.OutOrStdout(), "Policy is valid.")
		return err
	}
	resource := args[2]
	aliases := map[string]string{"account": "accounts", "app": "applications", "apps": "applications", "application": "applications", "appset": "applicationsets", "applicationset": "applicationsets", "cert": "certificates", "certs": "certificates", "certificate": "certificates", "cluster": "clusters", "extension": "extensions", "gpgkey": "gpgkeys", "key": "gpgkeys", "log": "logs", "proj": "projects", "projs": "projects", "project": "projects", "repo": "repositories", "repos": "repositories", "repository": "repositories"}
	if name := aliases[resource]; name != "" {
		resource = name
	}
	if strict, _ := f.GetBool("strict"); strict {
		crud := "create get update delete"
		allowed := map[string]string{"accounts": "create update", "applications": crud + " action override sync", "applicationsets": crud, "certificates": "create get delete", "clusters": crud, "extensions": "invoke", "gpgkeys": "create get delete", "logs": "get", "exec": "create", "projects": crud, "repositories": crud}
		actions, ok := allowed[resource]
		if !ok {
			return fmt.Errorf("%q is not a valid resource name", resource)
		}
		action, _, nested := strings.Cut(args[1], "/")
		if !slices.Contains(strings.Fields(actions), action) || nested && (resource != "applications" || !slices.Contains([]string{"delete", "update", "action"}, action)) {
			return fmt.Errorf("%q is not a valid action for %s", args[1], resource)
		}
	}
	obj := ""
	if len(args) > 3 {
		obj = args[3]
	}
	if (obj == "" || obj == "*") && slices.Contains([]string{"applications", "applicationsets", "logs", "exec", "clusters", "repositories"}, resource) {
		obj = "*/*"
	}
	role, _ := f.GetString("default-role")
	if role == "" {
		role = data["policy.default"]
	}
	allowed := false
	if role != "" {
		allowed, err = e.Enforce(role, resource, args[1], obj)
	}
	if err == nil && !allowed {
		allowed, err = e.Enforce(args[0], resource, args[1], obj)
	}
	if err != nil {
		return errors.New("could not evaluate RBAC policy")
	}
	if quiet, _ := f.GetBool("quiet"); !quiet {
		if allowed {
			fmt.Fprintln(c.OutOrStdout(), "Yes")
		} else {
			fmt.Fprintln(c.OutOrStdout(), "No")
		}
	}
	if !allowed {
		return productExitStatus(1)
	}
	return nil
}
