package commands

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"

	"github.com/spf13/cobra"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/yaml"
)

// Read legacy JSON discovery without linking the generated clients for every Kubernetes API group.
func preferredKubeResources(c *cobra.Command, k adminKube) ([]meta.APIResourceList, error) {
	cfg, err := k.config.ClientConfig()
	if err != nil {
		return nil, err
	}
	base, _, err := rest.DefaultServerUrlFor(cfg)
	if err != nil {
		return nil, err
	}
	transport, err := rest.TransportFor(cfg)
	if err != nil {
		return nil, err
	}
	client := &http.Client{Transport: transport, Timeout: cfg.Timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer client.CloseIdleConnections()
	read := func(path string, out any) error {
		address := base.JoinPath(path)
		req, err := http.NewRequestWithContext(c.Context(), http.MethodGet, address.String(), nil)
		if err != nil {
			return err
		}
		req.Header.Set("Accept", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			return fmt.Errorf("Kubernetes discovery %s returned HTTP %d", path, resp.StatusCode)
		}
		return json.NewDecoder(resp.Body).Decode(out)
	}
	var core meta.APIVersions
	if err := read("api", &core); err != nil {
		return nil, err
	}
	var groups meta.APIGroupList
	if err := read("apis", &groups); err != nil {
		return nil, err
	}
	var paths []string
	if len(core.Versions) > 0 {
		paths = append(paths, "api/"+url.PathEscape(core.Versions[0]))
	}
	for _, g := range groups.Groups {
		gv, err := schema.ParseGroupVersion(g.PreferredVersion.GroupVersion)
		if err != nil || gv.Group != g.Name || gv.Version == "" {
			return nil, errors.New("invalid Kubernetes discovery group")
		}
		paths = append(paths, "apis/"+url.PathEscape(gv.Group)+"/"+url.PathEscape(gv.Version))
	}
	var result []meta.APIResourceList
	for _, path := range paths {
		var group meta.APIResourceList
		if err := read(path, &group); err != nil {
			return nil, err
		}
		result = append(result, group)
	}
	return result, nil
}

func addAdminAllowList(parent *cobra.Command) {
	c := &cobra.Command{Use: "generate-allow-list CLUSTER_ROLE_FILE PROJECT", Short: "Generate a project resource allow list from a ClusterRole", Args: cobra.ExactArgs(2)}
	c.Flags().StringP("out", "o", "-", "Write the project to a file")
	addAdminKubeOperation(parent, c, func(c *cobra.Command, args []string, k adminKube) error {
		b, err := os.ReadFile(args[0])
		if err != nil {
			return err
		}
		var role struct {
			Kind  string
			Rules []struct{ APIGroups, Resources, Verbs []string }
		}
		if err := yaml.Unmarshal(b, &role); err != nil {
			return err
		}
		if role.Kind != "ClusterRole" {
			return errors.New("input must be a Kubernetes ClusterRole")
		}
		resources, err := preferredKubeResources(c, k)
		if err != nil {
			return err
		}
		kinds := []map[string]string{}
		for _, rule := range role.Rules {
			if len(rule.APIGroups) == 0 || !slices.ContainsFunc(rule.Verbs, func(v string) bool { return strings.EqualFold(v, "create") }) {
				continue
			}
			group := rule.APIGroups[0]
			for _, name := range rule.Resources {
				for _, r := range resources {
					gv, err := schema.ParseGroupVersion(r.GroupVersion)
					if err != nil {
						return err
					}
					if gv.Group == group {
						for _, v := range r.APIResources {
							if name == v.Name {
								kinds = append(kinds, map[string]string{"group": group, "kind": v.Kind})
							}
						}
					}
				}
			}
		}
		spec := map[string]any{}
		if len(kinds) > 0 {
			spec["namespaceResourceWhitelist"] = kinds
		}
		doc := map[string]any{"kind": "AppProject", "apiVersion": "argoproj.io/v1alpha1", "metadata": map[string]string{"name": args[1]}, "spec": spec}
		data, err := yaml.Marshal(doc)
		if err != nil {
			return err
		}
		file, _ := c.Flags().GetString("out")
		if file != "-" {
			return productWrite(file, data)
		}
		_, err = c.OutOrStdout().Write(data)
		return err
	})
}
