package commands

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"
)

const clusterService = "/cluster.ClusterService/"

func nativeClusters() []nativeAction {
	list := &cobra.Command{Use: "list", Short: "List configured clusters", Args: cobra.NoArgs}
	get := &cobra.Command{Use: "get SERVER/NAME...", Short: "Read cluster information", Args: cobra.MinimumNArgs(1)}
	list.Flags().StringP("output", "o", "wide", "Output format (wide, server, json or yaml)")
	get.Flags().StringP("output", "o", "yaml", "Output format (wide, server, json or yaml)")
	set := &cobra.Command{Use: "set NAME", Short: "Update cluster settings", Args: cobra.ExactArgs(1)}
	set.Flags().String("name", "", "New cluster name")
	set.Flags().StringArray("namespace", nil, "Managed namespace, or * to manage all")
	set.Flags().StringArray("label", nil, "Set a label (KEY=VALUE)")
	set.Flags().StringArray("annotation", nil, "Set an annotation (KEY=VALUE)")
	rotate := &cobra.Command{Use: "rotate-auth SERVER/NAME", Short: "Rotate the cluster bearer token", Args: cobra.ExactArgs(1)}
	remove := &cobra.Command{Use: "rm SERVER/NAME...", Short: "Remove cluster credentials", Args: cobra.MinimumNArgs(1)}
	remove.Flags().BoolP("yes", "y", false, "Confirm removal of cluster resources")
	return []nativeAction{{clusterRegistrationCmd(false), registerNativeCluster}, {remove, removeNativeCluster}, {list, readNativeCluster}, {get, readNativeCluster}, {set, setNativeCluster}, {rotate, func(c *cobra.Command, args []string, p *profileAPI) error {
		if err := p.client.Invoke(c.Context(), clusterService+"RotateAuth", p.token, clusterSelectorRequest(args[0]), nil); err != nil {
			return err
		}
		_, err := fmt.Fprintf(c.OutOrStdout(), "Cluster '%s' rotated auth\n", args[0])
		return err
	}}}
}
func clusterSelectorRequest(selector string) map[string]any {
	kind := "name"
	if strings.HasPrefix(selector, "https://") || strings.HasPrefix(selector, "http://") {
		kind = "server"
	}
	return map[string]any{"id": map[string]string{"type": kind, "value": selector}}
}
func readNativeCluster(c *cobra.Command, args []string, p *profileAPI) error {
	get := c.Name() == "get"
	items := []json.RawMessage{}
	if get {
		for _, arg := range args {
			var raw json.RawMessage
			if err := p.client.Invoke(c.Context(), clusterService+"Get", p.token, clusterSelectorRequest(arg), &raw); err != nil {
				return err
			}
			items = append(items, raw)
		}
	} else {
		var list struct{ Items []json.RawMessage }
		if err := p.client.Invoke(c.Context(), clusterService+"List", p.token, nil, &list); err != nil {
			return err
		}
		items = append(items, list.Items...)
	}
	format, _ := c.Flags().GetString("output")
	w := tabwriter.NewWriter(c.OutOrStdout(), 0, 0, 2, ' ', 0)
	switch format {
	case "json", "yaml":
		if get && len(items) == 1 {
			return writeNativeObject(c, items[0], format)
		}
		return writeNativeObject(c, items, format)
	case "wide", "":
		if !get {
			fmt.Fprintln(w, "SERVER\tNAME\tVERSION\tSTATUS\tMESSAGE\tPROJECT")
		}
	case "server":
	default:
		return fmt.Errorf("unknown output format: %s", format)
	}
	for _, raw := range items {
		var cl struct {
			Server, Name, Project string
			Namespaces            []string
			Info                  struct {
				ServerVersion   string
				ConnectionState struct{ Status, Message string }
			}
			Config struct {
				TLSClientConfig struct {
					Insecure bool
					CertData string
				}
				Username, BearerToken, ProxyURL string
				AWSAuthConfig                   *struct{}
				DisableCompression              bool
			}
		}
		if err := json.Unmarshal(raw, &cl); err != nil {
			return err
		}
		switch {
		case format == "server":
			fmt.Fprintln(w, cl.Server)
		case get:
			if cl.Name == "" {
				cl.Name = "-"
			}
			ns := "all namespaces"
			if len(cl.Namespaces) > 0 {
				ns = strings.Join(cl.Namespaces, ", ")
			}
			fmt.Fprintf(w, "Cluster information\n\n  Server URL:            %s\n  Server Name:           %s\n  Server Version:        %s\n  Namespaces:            %s\n", cl.Server, cl.Name, cl.Info.ServerVersion, ns)
			fmt.Fprintf(w, "\nTLS configuration\n\n  Client cert:           %t\n  Cert validation:       %t\n", cl.Config.TLSClientConfig.CertData != "", !cl.Config.TLSClientConfig.Insecure)
			fmt.Fprintf(w, "\nAuthentication\n\n  Basic authentication:  %t\n  oAuth authentication:  %t\n  AWS authentication:    %t\n\nDisable compression: %t\n\nUse proxy: %t\n\n", cl.Config.Username != "", cl.Config.BearerToken != "", cl.Config.AWSAuthConfig != nil, cl.Config.DisableCompression, cl.Config.ProxyURL != "")
		default:
			server := cl.Server
			if len(cl.Namespaces) > 0 {
				server = fmt.Sprintf("%s (%d namespaces)", server, len(cl.Namespaces))
			}
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", server, cl.Name, cl.Info.ServerVersion, cl.Info.ConnectionState.Status, cl.Info.ConnectionState.Message, cl.Project)
		}
	}
	return w.Flush()
}
func setNativeCluster(c *cobra.Command, args []string, p *profileAPI) error {
	f := c.Flags()
	var fields []string
	cl := map[string]any{}
	if name, _ := f.GetString("name"); name != "" {
		fields = append(fields, "name")
		cl["name"] = name
	}
	if ns, _ := f.GetStringArray("namespace"); len(ns) > 0 {
		if len(ns) == 1 && ns[0] == "*" {
			ns = []string{""}
		}
		cl["namespaces"] = ns
		fields = append(fields, "namespaces")
	}
	for _, flag := range []string{"label", "annotation"} {
		values, _ := f.GetStringArray(flag)
		if len(values) == 0 {
			continue
		}
		attrs := map[string]string{}
		for _, v := range values {
			k, val, ok := strings.Cut(v, "=")
			if !ok || k == "" {
				return errors.New("metadata must be supplied as KEY=VALUE")
			}
			attrs[k] = val
		}
		field := flag + "s"
		cl[field] = attrs
		fields = append(fields, field)
	}
	if len(fields) == 0 {
		fmt.Fprintln(c.OutOrStdout(), "Specify the cluster field to be updated.")
		return nil
	}
	req := map[string]any{"id": map[string]string{"type": "name", "value": args[0]}, "cluster": cl, "updatedFields": fields}
	if err := p.client.Invoke(c.Context(), clusterService+"Update", p.token, req, nil); err != nil {
		return err
	}
	_, err := fmt.Fprintf(c.OutOrStdout(), "Cluster '%s' updated.\n", args[0])
	return err
}
