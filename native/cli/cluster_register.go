package commands

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"

	"github.com/spf13/cobra"
	"golang.org/x/term"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
)

const managerAccount = "argocd-manager"

func clusterRegistrationCmd(spec bool) *cobra.Command {
	c := &cobra.Command{Use: "add CONTEXT", Short: "Register a Kubernetes cluster", Args: cobra.ExactArgs(1)}
	f := c.Flags()
	c.PersistentFlags().String("kubeconfig", "", "Path to the Kubernetes configuration")
	account := ""
	if spec {
		c.Use, c.Short = "generate-spec CONTEXT", "Generate a declarative cluster Secret"
		account = managerAccount
		f.String("bearer-token", "", "Cluster bearer token")
		f.Bool("generate-bearer-token", false, "Request a token from the target cluster")
		f.StringP("output", "o", "yaml", "Output format (yaml or json)")
	} else {
		f.BoolP("yes", "y", false, "Confirm service account creation")
		f.Bool("upsert", false, "Replace an existing registration")
		f.String("proxy-url", "", "Proxy URL for the target Kubernetes API")
	}
	f.String("service-account", account, "Service account used to manage the cluster")
	f.String("system-namespace", "kube-system", "Namespace of the service account")
	f.StringArray("label", nil, "Set a cluster label (key=value)")
	f.StringArray("annotation", nil, "Set a cluster annotation (key=value)")
	f.String("aws-cluster-name", "", "EKS cluster name")
	f.String("aws-role-arn", "", "AWS role ARN")
	f.String("aws-profile", "", "AWS profile")
	f.String("exec-command", "", "Credential provider executable")
	f.StringArray("exec-command-args", nil, "Credential provider argument")
	f.StringToString("exec-command-env", nil, "Credential provider environment")
	f.String("exec-command-api-version", "", "Credential provider API version")
	f.String("exec-command-install-hint", "", "Credential provider installation hint")
	f.String("name", "", "Registration name")
	f.String("project", "", "Project that owns the cluster")
	f.StringArray("namespace", nil, "Managed namespace")
	f.Bool("cluster-resources", false, "Manage cluster-scoped resources")
	f.Int64("shard", -1, "Application controller shard")
	f.Bool("disable-compression", false, "Disable Kubernetes HTTP compression")
	f.Bool("in-cluster", false, "Use the in-cluster Kubernetes API endpoint")
	f.String("cluster-endpoint", "", "Endpoint source (kubeconfig, kube-public or internal)")
	return c
}

func targetKubeConfig(path, name string) (*rest.Config, error) {
	rules := clientcmd.NewDefaultClientConfigLoadingRules()
	rules.ExplicitPath = path
	raw, err := rules.Load()
	if err != nil {
		return nil, err
	}
	if raw.Contexts[name] == nil {
		return nil, fmt.Errorf("context %q does not exist in kubeconfig", name)
	}
	return clientcmd.NewNonInteractiveClientConfig(*raw, name, &clientcmd.ConfigOverrides{}, nil).ClientConfig()
}

func publicClusterEndpoint(c *cobra.Command, cfg *rest.Config) (string, []byte, error) {
	k, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return "", nil, err
	}
	cm, err := k.Resource(kubeConfigMaps).Namespace("kube-public").Get(c.Context(), "cluster-info", metav1.GetOptions{})
	if err != nil {
		return "", nil, err
	}
	text, _, err := unstructured.NestedString(cm.Object, "data", "kubeconfig")
	if err != nil {
		return "", nil, err
	}
	config, err := clientcmd.Load([]byte(text))
	if err != nil || len(config.Clusters) != 1 {
		return "", nil, errors.New("invalid kube-public cluster-info")
	}
	for _, cl := range config.Clusters {
		if cl != nil && cl.Server != "" {
			return cl.Server, cl.CertificateAuthorityData, nil
		}
	}
	return "", nil, errors.New("missing kube-public endpoint")
}

func registerNativeCluster(c *cobra.Command, args []string, p *profileAPI) error {
	f := c.Flags()
	get := func(key string) string { s, _ := f.GetString(key); return s }
	spec := c.Name() == "generate-spec"
	internal, _ := f.GetBool("in-cluster")
	endpoint := get("cluster-endpoint")
	if internal && endpoint != "" {
		return errors.New("--in-cluster and --cluster-endpoint are mutually exclusive")
	}
	switch endpoint {
	case "", "internal", "kubeconfig", "kube-public":
	default:
		return errors.New("unknown cluster endpoint source")
	}
	mode := ""
	if spec {
		mode = get("output")
		if mode != "json" && mode != "yaml" {
			return errors.New("output must be json or yaml")
		}
	}
	name := get("name")
	if name == "" {
		name = args[0]
	}
	attrs := map[string]map[string]any{"label": {}, "annotation": {}}
	for _, key := range []string{"label", "annotation"} {
		v, _ := f.GetStringArray(key)
		if err := mergeAppPairs(attrs[key], v, true); err != nil {
			return err
		}
	}
	const lastApplied = "kubectl.kubernetes.io/last-applied-configuration"
	if attrs["annotation"][lastApplied] != nil {
		return errors.New("last-applied-configuration cannot be set on cluster credentials")
	}
	cfg, err := targetKubeConfig(get("kubeconfig"), args[0])
	if err != nil {
		return err
	}
	if err := rest.LoadTLSFiles(cfg); err != nil {
		return err
	}
	proxy := ""
	if !spec {
		proxy = get("proxy-url")
	}
	if proxy != "" {
		u, err := url.Parse(proxy)
		if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https" && u.Scheme != "socks5") {
			return errors.New("invalid cluster proxy URL")
		}
		cfg.Proxy = http.ProxyURL(u)
	} else if cfg.Proxy != nil {
		req, err := http.NewRequest(http.MethodGet, cfg.Host, nil)
		if err != nil {
			return err
		}
		u, err := cfg.Proxy(req)
		if err != nil {
			return err
		}
		if u != nil {
			proxy = u.String()
		}
	}
	server, caData := cfg.Host, cfg.CAData
	if internal || endpoint == "internal" {
		server = localKubeServer
	} else if endpoint == "kube-public" && !spec {
		if addr, ca, err := publicClusterEndpoint(c, cfg); err == nil {
			server, caData = addr, ca
		} else {
			fmt.Fprintln(c.ErrOrStderr(), "Could not read kube-public cluster-info. Using the kubeconfig endpoint.")
		}
	}
	tls := map[string]any{"insecure": cfg.Insecure}
	if cfg.ServerName != "" {
		tls["serverName"] = cfg.ServerName
	}
	for k, b := range map[string][]byte{"caData": caData, "certData": cfg.CertData, "keyData": cfg.KeyData} {
		if len(b) > 0 {
			tls[k] = b
		}
	}
	config := map[string]any{"tlsClientConfig": tls}
	if noCompress, _ := f.GetBool("disable-compression"); noCompress || cfg.DisableCompression {
		config["disableCompression"] = true
	}
	if proxy != "" {
		config["proxyUrl"] = proxy
	}
	ns, _ := f.GetStringArray("namespace")
	switch {
	case get("aws-cluster-name") != "":
		aws := map[string]string{"clusterName": get("aws-cluster-name")}
		if s := get("aws-role-arn"); s != "" {
			aws["roleARN"] = s
		}
		if s := get("aws-profile"); s != "" {
			aws["profile"] = s
		}
		config["awsAuthConfig"] = aws
	case get("exec-command") != "":
		params, _ := f.GetStringArray("exec-command-args")
		env, _ := f.GetStringToString("exec-command-env")
		config["execProviderConfig"] = map[string]any{"command": get("exec-command"), "args": params, "env": env, "apiVersion": get("exec-command-api-version"), "installHint": get("exec-command-install-hint")}
	default:
		var token string
		generate := !spec
		if spec {
			token = get("bearer-token")
			generate, _ = f.GetBool("generate-bearer-token")
			if token == "" {
				token = "bearer-token"
			}
		}
		if generate {
			service := get("service-account")
			k, err := dynamic.NewForConfig(cfg)
			if err != nil {
				return err
			}
			if service == "" {
				yes, _ := f.GetBool("yes")
				if !yes && term.IsTerminal(int(os.Stdout.Fd())) {
					ok, err := askConfirmation(c, fmt.Sprintf("Create the %s service account and grant access in context %q? [y/n] ", managerAccount, args[0]))
					if err != nil {
						return err
					}
					if !ok {
						return errors.New("cluster registration cancelled")
					}
				}
				service = managerAccount
				if err := installManagerRoles(c.Context(), k, get("system-namespace"), ns); err != nil {
					return err
				}
			}
			token, err = managerServiceToken(c.Context(), k, get("system-namespace"), service)
			if err != nil {
				return err
			}
		}
		if len(cfg.CertData) == 0 || len(cfg.KeyData) == 0 {
			config["bearerToken"] = token
		}
	}
	shard, _ := f.GetInt64("shard")
	project := get("project")
	all, _ := f.GetBool("cluster-resources")
	if spec {
		b, err := json.Marshal(config)
		if err != nil {
			return err
		}
		data := map[string]string{"server": server, "name": name, "config": string(b)}
		if len(ns) > 0 {
			data["namespaces"] = strings.Join(ns, ",")
		}
		if all {
			data["clusterResources"] = "true"
		}
		if shard >= 0 {
			data["shard"] = fmt.Sprint(shard)
		}
		if project != "" {
			data["project"] = project
		}
		id, err := clusterSecretName(server)
		if err != nil {
			return err
		}
		attrs["label"]["argocd.argoproj.io/secret-type"] = "cluster"
		attrs["annotation"]["managed-by"] = "argocd.argoproj.io"
		return writeNativeObject(c, map[string]any{"apiVersion": "v1", "kind": "Secret", "metadata": map[string]any{"name": id, "labels": attrs["label"], "annotations": attrs["annotation"]}, "stringData": data}, mode)
	}
	cl := map[string]any{"server": server, "name": name, "config": config, "namespaces": ns, "clusterResources": all, "project": project, "labels": attrs["label"], "annotations": attrs["annotation"]}
	if shard >= 0 {
		cl["shard"] = shard
	}
	upsert, _ := f.GetBool("upsert")
	if err := p.client.Invoke(c.Context(), clusterService+"Create", p.token, map[string]any{"cluster": cl, "upsert": upsert}, nil); err != nil {
		return err
	}
	_, err = fmt.Fprintf(c.OutOrStdout(), "Cluster '%s' added\n", server)
	return err
}

func removeNativeCluster(c *cobra.Command, args []string, p *profileAPI) error {
	all, _ := c.Flags().GetBool("yes")
	input := bufio.NewReader(c.InOrStdin())
	path, _ := c.Flags().GetString("kubeconfig")
	for _, sel := range args {
		if !all {
			fmt.Fprintf(c.OutOrStdout(), "Remove %s and its management permissions? Applications on this cluster will report Unknown health. [y/n", sel)
			if len(args) > 1 {
				fmt.Fprint(c.OutOrStdout(), "/a")
			}
			fmt.Fprint(c.OutOrStdout(), "] ")
			line, err := input.ReadString('\n')
			if err != nil {
				return err
			}
			ans := strings.ToLower(strings.TrimSpace(line))
			if ans == "a" && len(args) > 1 {
				all = true
			} else if ans != "y" && ans != "yes" {
				fmt.Fprintf(c.OutOrStdout(), "Removal of %s cancelled.\n", sel)
				continue
			}
		}
		q := clusterSelectorRequest(sel)
		var cl struct{ Name, Server string }
		if err := p.client.Invoke(c.Context(), clusterService+"Get", p.token, q, &cl); err != nil {
			return err
		}
		cfg, err := targetKubeConfig(path, cl.Name)
		if err != nil {
			return err
		}
		if strings.TrimRight(cfg.Host, "/") != strings.TrimRight(cl.Server, "/") && cl.Server != localKubeServer {
			addr, _, err := publicClusterEndpoint(c, cfg)
			if err != nil || strings.TrimRight(addr, "/") != strings.TrimRight(cl.Server, "/") {
				return errors.New("kubeconfig context points to a different registered server")
			}
		}
		k, err := dynamic.NewForConfig(cfg)
		if err != nil {
			return err
		}
		if err := p.client.Invoke(c.Context(), clusterService+"Delete", p.token, q, nil); err != nil {
			return err
		}
		fmt.Fprintf(c.OutOrStdout(), "Cluster '%s' removed\n", sel)
		if err := uninstallManagerRoles(c.Context(), k); err != nil {
			return fmt.Errorf("registration removed, RBAC cleanup in context %q failed: %w", cl.Name, err)
		}
	}
	return nil
}
