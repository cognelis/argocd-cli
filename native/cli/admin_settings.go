package commands

import (
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/yaml"
)

type settingsFiles struct {
	values  map[string]string
	secrets map[string][]byte
}
type resourceCustomization struct {
	Health                string `json:"health.lua"`
	Open                  bool   `json:"health.lua.useOpenLibs"`
	Actions               string
	IgnoreDifferences     string
	IgnoreResourceUpdates string
	KnownTypeFields       []struct{ Field, Type string }
}
type compareSettings struct {
	IgnoreResourceStatusField          string
	IgnoreDifferencesOnResourceUpdates bool
}

func addAdminSettings(root *cobra.Command) {
	admin := nativeGroup(root, "admin")
	group := &cobra.Command{Use: "settings", Short: "Validate Argo CD settings and troubleshoot resource overrides"}
	if old, _, _ := admin.Find([]string{"settings"}); old != admin {
		admin.RemoveCommand(old)
	}
	admin.AddCommand(group)
	cfg := addKubeFlags(group)
	f := group.PersistentFlags()
	f.String("argocd-cm-path", "", "Read the local Argo CD configuration ConfigMap")
	f.String("argocd-secret-path", "", "Read the local Argo CD settings Secret")
	f.Bool("load-cluster-settings", false, "Read settings from the selected Kubernetes context")
	validate := &cobra.Command{Use: "validate", Short: "Validate Argo CD configuration", Args: cobra.NoArgs, Annotations: map[string]string{"product": "true"}}
	validate.Flags().StringArray("group", nil, "Settings group (general, accounts, kustomize or resource-overrides)")
	validate.RunE = func(c *cobra.Command, _ []string) error {
		files, err := loadAdminSettings(c, cfg)
		if err != nil {
			return err
		}
		groups, _ := c.Flags().GetStringArray("group")
		if len(groups) == 0 {
			groups = []string{"accounts", "general", "kustomize", "resource-overrides"}
		}
		for i, g := range groups {
			if !slices.Contains([]string{"general", "accounts", "kustomize", "resource-overrides"}, g) {
				return fmt.Errorf("unknown settings group %q", g)
			}
			if i > 0 {
				fmt.Fprintln(c.OutOrStdout())
			}
			summary, err := files.validate(g)
			if err != nil {
				fmt.Fprintf(c.OutOrStdout(), "❌ %s\n%s\n", g, err)
				continue
			}
			fmt.Fprintf(c.OutOrStdout(), "✅ %s\n%s\n", g, summary)
		}
		return nil
	}
	group.AddCommand(validate)
	overrides := nativeGroup(root, "admin settings resource-overrides")
	for _, n := range []string{"health", "ignore-differences", "ignore-resource-updates", "list-actions", "run-action"} {
		c := &cobra.Command{Use: n + " RESOURCE_YAML", Short: "Evaluate " + n + " for a local resource", Args: cobra.ExactArgs(1), Annotations: map[string]string{"product": "true"}}
		if n == "run-action" {
			c.Use += " ACTION"
			c.Aliases = []string{"action"}
			c.Args = cobra.ExactArgs(2)
			c.Flags().StringArray("param", nil, "Action parameter (key=value)")
		}
		if n == "ignore-resource-updates" {
			c.Flags().Duration("ignore-normalizer-jq-execution-timeout", time.Second, "Maximum duration of a jq normalization expression")
		}
		c.RunE = func(c *cobra.Command, args []string) error {
			files, err := loadAdminSettings(c, cfg)
			if err != nil {
				return err
			}
			return files.resourceOverride(c, args)
		}
		overrides.AddCommand(c)
	}
	addAdminRBAC(root)
}

func loadAdminSettings(c *cobra.Command, cfg clientcmd.ClientConfig) (settingsFiles, error) {
	var files settingsFiles
	load, _ := c.Flags().GetBool("load-cluster-settings")
	for _, spec := range []struct {
		flag, name string
		secret     bool
	}{{"argocd-cm-path", "argocd-cm", false}, {"argocd-secret-path", "argocd-secret", true}} {
		file, _ := c.Flags().GetString(spec.flag)
		var data, stringsData map[string]string
		switch {
		case file != "":
			b, err := os.ReadFile(file)
			if err != nil {
				return files, err
			}
			var o struct{ Data, StringData map[string]string }
			if err := yaml.Unmarshal(b, &o); err != nil {
				return files, fmt.Errorf("invalid %s document", spec.name)
			}
			data, stringsData = o.Data, o.StringData
		case load:
			conf, err := cfg.ClientConfig()
			if err != nil {
				return files, err
			}
			ns, _, err := cfg.Namespace()
			if err != nil {
				return files, err
			}
			k, err := dynamic.NewForConfig(conf)
			if err != nil {
				return files, err
			}
			gvr := kubeConfigMaps
			if spec.secret {
				gvr = kubeSecrets
			}
			o, err := k.Resource(gvr).Namespace(ns).Get(c.Context(), spec.name, meta.GetOptions{})
			if err != nil {
				return files, err
			}
			data, _, err = unstructured.NestedStringMap(o.Object, "data")
			if err != nil {
				return files, fmt.Errorf("invalid %s data", spec.name)
			}
		case !spec.secret:
			return files, errors.New("provide --argocd-cm-path or --load-cluster-settings")
		default:
			continue
		}
		if !spec.secret {
			files.values = data
			continue
		}
		files.secrets = map[string][]byte{}
		for k, v := range data {
			b, err := base64.StdEncoding.DecodeString(v)
			if err != nil {
				return files, errors.New("invalid base64 in settings Secret")
			}
			files.secrets[k] = b
		}
		for k, v := range stringsData {
			files.secrets[k] = []byte(v)
		}
	}
	return files, nil
}

func (s settingsFiles) customizations() (map[string]resourceCustomization, compareSettings, error) {
	rules := map[string]resourceCustomization{}
	var compare compareSettings
	if err := yaml.Unmarshal([]byte(s.values["resource.compareoptions"]), &compare); err != nil {
		return nil, compare, errors.New("invalid resource.compareoptions")
	}
	if err := yaml.Unmarshal([]byte(s.values["resource.customizations"]), &rules); err != nil {
		return nil, compare, errors.New("invalid resource.customizations")
	}
	if rules == nil {
		rules = map[string]resourceCustomization{}
	}
	for _, k := range slices.Sorted(maps.Keys(s.values)) {
		if !strings.HasPrefix(k, "resource.customizations.") {
			continue
		}
		suffix := strings.TrimPrefix(k, "resource.customizations.")
		key, gk, ok := strings.Cut(suffix, ".")
		if !ok {
			continue
		}
		if gk == "" || strings.Count(gk, "_") > 1 {
			return nil, compare, errors.New("invalid resource customization group and kind")
		}
		if gk == "all" {
			gk = "*/*"
		} else {
			gk = strings.Replace(gk, "_", "/", 1)
		}
		r := rules[gk]
		v := s.values[k]
		switch key {
		case "health":
			r.Health = v
		case "useOpenLibs":
			b, err := strconv.ParseBool(v)
			if err != nil {
				return nil, compare, errors.New("invalid useOpenLibs")
			}
			r.Open = b
		case "actions":
			r.Actions = v
		case "ignoreDifferences":
			r.IgnoreDifferences = v
		case "ignoreResourceUpdates":
			r.IgnoreResourceUpdates = v
		case "knownTypeFields":
			if err := yaml.Unmarshal([]byte(v), &r.KnownTypeFields); err != nil {
				return nil, compare, errors.New("invalid knownTypeFields")
			}
		default:
			return nil, compare, fmt.Errorf("unknown resource customization type %q", key)
		}
		rules[gk] = r
	}
	for _, r := range rules {
		for _, v := range []string{r.IgnoreResourceUpdates, r.IgnoreDifferences} {
			if v != "" {
				var rule appIgnoreRule
				if err := yaml.Unmarshal([]byte(v), &rule); err != nil {
					return nil, compare, errors.New("invalid resource ignore rule")
				}
			}
		}
	}
	return rules, compare, nil
}

func (s settingsFiles) validate(group string) (string, error) {
	d := s.values
	switch group {
	case "general":
		if s.secrets != nil {
			if len(s.secrets["server.secretkey"]) == 0 {
				return "", errors.New("server.secretkey is missing")
			}
			if len(s.secrets["tls.crt"])+len(s.secrets["tls.key"]) > 0 {
				if _, err := tls.X509KeyPair(s.secrets["tls.crt"], s.secrets["tls.key"]); err != nil {
					return "", errors.New("invalid TLS certificate or private key")
				}
			}
		}
		provider := ""
		if d["dex.config"] != "" {
			provider = "Dex"
		} else if v := d["oidc.config"]; v != "" {
			provider = "OIDC"
			var oidc struct {
				Issuer, UserInfoBaseURL string
				Azure                   *struct{ GraphAPIEndpoint string }
			}
			if err := yaml.Unmarshal([]byte(v), &oidc); err != nil {
				return "", errors.New("invalid oidc.config")
			}
			urls := []string{oidc.Issuer, oidc.UserInfoBaseURL}
			if oidc.Azure != nil && oidc.Azure.GraphAPIEndpoint != "" {
				u, err := url.Parse(oidc.Azure.GraphAPIEndpoint)
				if err != nil || u.Scheme != "https" || !slices.Contains([]string{"graph.microsoft.com", "graph.microsoft.us", "graph.microsoft.de", "microsoftgraph.chinacloudapi.cn"}, u.Hostname()) {
					return "", errors.New("invalid Azure Graph API endpoint")
				}
			}
			for _, v := range urls {
				if v == "" {
					continue
				}
				u, err := url.Parse(v)
				if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
					return "", errors.New("invalid OIDC endpoint")
				}
			}
		}
		if provider == "" {
			return "SSO is not configured", nil
		}
		summary := provider + " is configured"
		if d["url"] == "" {
			summary += " ('url' field is missing)"
		}
		return summary, nil
	case "accounts":
		users := map[string]bool{"admin": true}
		for key := range d {
			n, ok := strings.CutPrefix(key, "accounts.")
			if !ok || n == "" || strings.HasSuffix(n, ".enabled") {
				continue
			}
			users[n] = true
		}
		for name := range users {
			prefix := "accounts." + name
			if name == "admin" {
				prefix = "admin"
			}
			if v := s.secrets[prefix+".tokens"]; len(v) > 0 {
				var tokens []struct {
					ID       string
					Iat, Exp int64
				}
				if err := json.Unmarshal(v, &tokens); err != nil {
					return "", errors.New("invalid account token metadata")
				}
			}
			if v := s.secrets[prefix+".passwordMtime"]; len(v) > 0 {
				if _, err := time.Parse(time.RFC3339, string(v)); err != nil {
					return "", errors.New("invalid account password timestamp")
				}
			}
		}
		return fmt.Sprintf("%d accounts", len(users)), nil
	case "kustomize":
		summary := d["kustomize.buildOptions"]
		if summary == "" {
			summary = "default options"
		}
		n := 0
		for k := range d {
			if strings.HasPrefix(k, "kustomize.path.") {
				n++
			}
		}
		if n > 0 {
			summary += fmt.Sprintf(" (%d versions)", n)
		}
		return summary, nil
	case "resource-overrides":
		rules, compare, err := s.customizations()
		if err != nil {
			return "", err
		}
		switch strings.ToLower(compare.IgnoreResourceStatusField) {
		case "none", "off", "false":
		case "crd":
			rules["apiextensions.k8s.io/CustomResourceDefinition"] = resourceCustomization{}
		default:
			rules["*/*"] = resourceCustomization{}
		}
		return fmt.Sprintf("%d resource overrides", len(rules)), nil
	default:
		return "", fmt.Errorf("unknown settings group %q", group)
	}
}
