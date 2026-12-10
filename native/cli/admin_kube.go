package commands

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/spf13/cobra"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	_ "k8s.io/client-go/plugin/pkg/client/auth/oidc"
	"k8s.io/client-go/tools/clientcmd"
)

var kubeSecrets = schema.GroupVersionResource{Version: "v1", Resource: "secrets"}
var kubeProjects = schema.GroupVersionResource{Group: "argoproj.io", Version: "v1alpha1", Resource: "appprojects"}
var kubeApplications = schema.GroupVersionResource{Group: "argoproj.io", Version: "v1alpha1", Resource: "applications"}

type adminKube struct {
	dynamic.Interface
	namespace string
	config    clientcmd.ClientConfig
}

func (k adminKube) namespaced(resource schema.GroupVersionResource) dynamic.ResourceInterface {
	return k.Resource(resource).Namespace(k.namespace)
}

func addKubeFlags(c *cobra.Command) clientcmd.ClientConfig {
	loading := clientcmd.NewDefaultClientConfigLoadingRules()
	overrides := new(clientcmd.ConfigOverrides)
	f := c.PersistentFlags()
	f.StringVar(&loading.ExplicitPath, "kubeconfig", "", "Path to a Kubernetes configuration file")
	clientcmd.BindOverrideFlags(overrides, f, clientcmd.RecommendedConfigOverrideFlags(""))
	return clientcmd.NewNonInteractiveDeferredLoadingClientConfig(loading, overrides)
}

func openAdminKube(cfg clientcmd.ClientConfig) (adminKube, error) {
	rest, err := cfg.ClientConfig()
	if err != nil {
		return adminKube{}, err
	}
	ns, _, err := cfg.Namespace()
	if err != nil {
		return adminKube{}, err
	}
	client, err := dynamic.NewForConfig(rest)
	if err != nil {
		return adminKube{}, err
	}
	return adminKube{client, ns, cfg}, nil
}

func addAdminKubeOperation(parent *cobra.Command, c *cobra.Command, run func(*cobra.Command, []string, adminKube) error) {
	cfg := addKubeFlags(c)
	c.Annotations = map[string]string{"product": "true"}
	c.RunE = func(c *cobra.Command, args []string) error {
		k, err := openAdminKube(cfg)
		if err != nil {
			return err
		}
		return run(c, args, k)
	}
	if old, _, _ := parent.Find([]string{c.Name()}); old != parent {
		parent.RemoveCommand(old)
	}
	parent.AddCommand(c)
}

func addNativeAdminKube(root *cobra.Command) {
	admin := nativeGroup(root, "admin")
	for _, name := range []string{"initial-password", "redis-initial-password"} {
		c := &cobra.Command{Use: name, Short: "Manage initial Argo CD credentials", Args: cobra.NoArgs}
		addAdminKubeOperation(admin, c, initialClusterPassword)
	}
	c := &cobra.Command{Use: "update-role-policy PROJECT_GLOB MODIFICATION ACTION", Short: "Update matching project role policies", Args: cobra.ExactArgs(3)}
	f := c.Flags()
	f.String("resource", "", "Policy resource")
	f.String("scope", "", "Policy scope")
	f.String("role", "*", "Role name pattern")
	f.String("permission", "", "Permission to apply")
	f.Bool("dry-run", true, "Preview changes")
	addAdminKubeOperation(nativeGroup(root, "admin proj"), c, bulkProjectPolicies)
	addAdminReconcileDiff(nativeGroup(root, "admin app"))
	addAdminEngine(root)
	addAdminAllowList(nativeGroup(root, "admin proj"))
	addAdminClusters(root)
	addNotifications(root)
	addAdminBackup(admin)
	addAdminSettings(root)
}

func initialClusterPassword(c *cobra.Command, _ []string, k adminKube) error {
	secrets := k.namespaced(kubeSecrets)
	ctx := c.Context()
	key, name := "password", "argocd-initial-admin-secret"
	redis := c.Name() == "redis-initial-password"
	if redis {
		key, name = "auth", "argocd-redis"
		fmt.Fprintf(c.OutOrStdout(), "Checking for initial Redis password in secret %s/%s at key %s.\n", k.namespace, name, key)
		secret := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "Secret", "metadata": map[string]any{"name": name, "namespace": k.namespace}, "type": "Opaque", "data": map[string]any{key: base64.StdEncoding.EncodeToString([]byte(rand.Text()))}}}
		if _, err := secrets.Create(ctx, secret, meta.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
			return err
		}
		fmt.Fprintf(c.OutOrStdout(), "Argo CD Redis secret state confirmed: secret name %s.\n", name)
	}
	secret, err := secrets.Get(ctx, name, meta.GetOptions{})
	if err != nil {
		return err
	}
	encoded, ok, err := unstructured.NestedString(secret.Object, "data", key)
	if err != nil || !ok {
		return fmt.Errorf("missing %s key in Secret %s", key, name)
	}
	if redis {
		fmt.Fprintln(c.OutOrStdout(), "Password secret is configured properly.")
		return nil
	}
	password, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return errors.New("invalid password encoding in Secret")
	}
	fmt.Fprintf(c.OutOrStdout(), "%s\n\nUse this password for first login and change it with argocd-cli account update-password.\n", password)
	return nil
}

func listKubeResources(ctx context.Context, client dynamic.ResourceInterface, selector string) ([]unstructured.Unstructured, error) {
	return listKubeResourcesWithOptions(ctx, client, meta.ListOptions{LabelSelector: selector})
}

func listKubeResourcesWithOptions(ctx context.Context, client dynamic.ResourceInterface, opts meta.ListOptions) ([]unstructured.Unstructured, error) {
	opts.Limit = 500
	var objects []unstructured.Unstructured
	for {
		result, err := client.List(ctx, opts)
		if err != nil {
			return nil, err
		}
		objects = append(objects, result.Items...)
		opts.Continue = result.GetContinue()
		if opts.Continue == "" {
			return objects, nil
		}
	}
}

func bulkProjectPolicies(c *cobra.Command, args []string, k adminKube) error {
	projectPattern, operation, action := args[0], args[1], args[2]
	f := c.Flags()
	resource, _ := f.GetString("resource")
	scope, _ := f.GetString("scope")
	permission, _ := f.GetString("permission")
	rolePattern, _ := f.GetString("role")
	dry, _ := f.GetBool("dry-run")
	if operation != "set" && operation != "remove" {
		return errors.New("choose set or remove")
	}
	if operation == "set" && (scope == "" || resource == "" || (permission != "allow" && permission != "deny")) {
		return errors.New("set requires --resource, --scope and --permission allow or deny")
	}
	for _, value := range []string{resource, action, scope} {
		if strings.ContainsAny(value, ",\r\n") {
			return errors.New("invalid policy field")
		}
	}
	for _, pattern := range []string{projectPattern, rolePattern} {
		if _, err := path.Match(pattern, ""); err != nil {
			return err
		}
	}
	client := k.namespaced(kubeProjects)
	projects, err := listKubeResources(c.Context(), client, "")
	if err != nil {
		return err
	}
	for _, project := range projects {
		name := project.GetName()
		matches, _ := path.Match(projectPattern, name)
		if !matches {
			continue
		}
		old := project.DeepCopy()
		roles, _, err := unstructured.NestedSlice(project.Object, "spec", "roles")
		if err != nil {
			return err
		}
		changed := false
		for _, entry := range roles {
			role, ok := entry.(map[string]any)
			if !ok {
				return errors.New("invalid project role")
			}
			roleName, _ := role["name"].(string)
			match, _ := path.Match(rolePattern, roleName)
			if !match {
				continue
			}
			policies, _, err := unstructured.NestedStringSlice(role, "policies")
			if err != nil {
				return err
			}
			i := slices.IndexFunc(policies, func(policy string) bool {
				parts := strings.Split(policy, ",")
				return len(parts) == 6 && strings.TrimSpace(parts[3]) == action
			})
			if operation == "remove" {
				if i < 0 {
					continue
				}
				policies = slices.Delete(policies, i, i+1)
			} else {
				value := fmt.Sprintf("p, proj:%s:%s, %s, %s, %s/%s, %s", name, roleName, resource, action, name, scope, permission)
				if i < 0 {
					policies = append(policies, value)
				} else {
					if policies[i] == value {
						continue
					}
					policies[i] = value
				}
			}
			if err := unstructured.SetNestedStringSlice(role, policies, "policies"); err != nil {
				return err
			}
			changed = true
		}
		if !changed {
			continue
		}
		if err := unstructured.SetNestedSlice(project.Object, roles, "spec", "roles"); err != nil {
			return err
		}
		fmt.Fprintf(c.OutOrStdout(), "===== %s ======\n", name)
		if _, err := nativeObjectDiff(c, old.Object, project.Object); err != nil {
			return err
		}
		if !dry {
			if _, err := client.Update(c.Context(), &project, meta.UpdateOptions{}); err != nil {
				return err
			}
		}
	}
	return nil
}
