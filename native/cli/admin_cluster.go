package commands

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"maps"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/gobwas/glob"
	"github.com/spf13/cobra"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	kcfg "k8s.io/client-go/tools/clientcmd/api"
)

const localKubeServer = "https://kubernetes.default.svc"

var kubeConfigMaps = schema.GroupVersionResource{Version: "v1", Resource: "configmaps"}

type kubeCluster struct {
	server, name string
	data         map[string]string
	secret       *unstructured.Unstructured
}

func readKubeClusters(c *cobra.Command, k adminKube) (map[string]*kubeCluster, error) {
	secrets, err := listKubeResources(c.Context(), k.namespaced(kubeSecrets), "argocd.argoproj.io/secret-type=cluster")
	if err != nil {
		return nil, err
	}
	cm, err := k.namespaced(kubeConfigMaps).Get(c.Context(), "argocd-cm", meta.GetOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return nil, err
	}
	enabled := true
	if cm != nil {
		flag, _, err := unstructured.NestedString(cm.Object, "data", "cluster.inClusterEnabled")
		if err != nil {
			return nil, err
		}
		enabled = flag != "false"
	}
	clusters := map[string]*kubeCluster{}
	for i := range secrets {
		secret := &secrets[i]
		encoded, _, err := unstructured.NestedStringMap(secret.Object, "data")
		if err != nil {
			return nil, err
		}
		data := map[string]string{}
		for k, v := range encoded {
			b, err := base64.StdEncoding.DecodeString(v)
			if err != nil {
				return nil, errors.New("invalid cluster Secret data")
			}
			data[k] = string(b)
		}
		server := strings.TrimRight(data["server"], "/")
		if server == "" {
			return nil, fmt.Errorf("cluster Secret %q has no server", secret.GetName())
		}
		if server == localKubeServer && !enabled {
			continue
		}
		if clusters[server] != nil {
			return nil, fmt.Errorf("multiple cluster Secrets specify server %q", server)
		}
		name := data["name"]
		if name == "" {
			name = server
		}
		clusters[server] = &kubeCluster{server, name, data, secret}
	}
	if enabled && clusters[localKubeServer] == nil {
		clusters[localKubeServer] = &kubeCluster{server: localKubeServer, name: "in-cluster", data: map[string]string{"name": "in-cluster", "server": localKubeServer, "config": "{}"}}
	}
	return clusters, nil
}

func addAdminClusters(root *cobra.Command) {
	parent := nativeGroup(root, "admin cluster")
	addAdminClusterStats(parent)
	spec := clusterRegistrationCmd(true)
	spec.Annotations = map[string]string{"product": "true"}
	spec.RunE = func(c *cobra.Command, args []string) error { return registerNativeCluster(c, args, nil) }
	if old, _, _ := parent.Find([]string{spec.Name()}); old != parent {
		parent.RemoveCommand(old)
	}
	parent.AddCommand(spec)
	c := &cobra.Command{Use: "namespaces", Short: "List namespaces managed on each cluster", Args: cobra.NoArgs}
	addAdminKubeOperation(parent, c, clusterNamespaces)
	for _, name := range []string{"enable-namespaced-mode", "disable-namespaced-mode"} {
		child := &cobra.Command{Use: name + " PATTERN", Short: "Change namespace restrictions for matching clusters", Args: cobra.ExactArgs(1)}
		child.Flags().Bool("dry-run", true, "Preview changes")
		if name == "enable-namespaced-mode" {
			child.Flags().Int("max-namespace-count", 0, "Maximum number of managed namespaces")
			child.Flags().Bool("cluster-resources", false, "Allow cluster-scoped resources")
		}
		addAdminKubeOperation(c, child, clusterNamespaces)
	}
	config := &cobra.Command{Use: "kubeconfig SERVER OUTPUT_PATH", Short: "Write a kubeconfig for a registered cluster", Args: cobra.ExactArgs(2)}
	addAdminKubeOperation(parent, config, func(c *cobra.Command, args []string, k adminKube) error {
		clusters, err := readKubeClusters(c, k)
		if err != nil {
			return err
		}
		cl := clusters[strings.TrimRight(args[0], "/")]
		if cl == nil {
			return errors.New("cluster not found")
		}
		conf, err := cl.kubeconfig(k)
		if err != nil {
			return err
		}
		raw, err := clientcmd.Write(*conf)
		if err != nil {
			return err
		}
		return productWrite(args[1], raw)
	})
}

func clusterNamespaces(c *cobra.Command, args []string, k adminKube) error {
	clusters, err := readKubeClusters(c, k)
	if err != nil {
		return err
	}
	apps, err := listKubeResources(c.Context(), k.namespaced(kubeApplications), "")
	if err != nil {
		return err
	}
	byName := map[string][]string{}
	used := map[string]map[string]bool{}
	for url, cl := range clusters {
		byName[cl.name] = append(byName[cl.name], url)
		used[url] = map[string]bool{}
	}
	for _, app := range apps {
		dest, _, err := unstructured.NestedStringMap(app.Object, "spec", "destination")
		if err != nil {
			return err
		}
		server, name := strings.TrimRight(dest["server"], "/"), dest["name"]
		if name != "" {
			if server != "" || len(byName[name]) != 1 {
				return fmt.Errorf("ambiguous or unknown destination for application %q", app.GetName())
			}
			server = byName[name][0]
		}
		if used[server] == nil {
			return fmt.Errorf("unknown destination for application %q", app.GetName())
		}
		resources, _, err := unstructured.NestedSlice(app.Object, "status", "resources")
		if err != nil {
			return err
		}
		if len(resources) == 0 {
			if ns := dest["namespace"]; ns != "" {
				used[server][ns] = true
			}
		}
		for _, r := range resources {
			obj, ok := r.(map[string]any)
			if !ok {
				return errors.New("invalid application resource")
			}
			if ns, _ := obj["namespace"].(string); ns != "" {
				used[server][ns] = true
			}
		}
	}
	list := c.Name() == "namespaces"
	var pattern glob.Glob
	if !list {
		pattern, err = glob.Compile(args[0])
		if err != nil {
			return err
		}
	}
	w := tabwriter.NewWriter(c.OutOrStdout(), 0, 0, 2, ' ', 0)
	if list {
		fmt.Fprintln(w, "CLUSTER\tNAMESPACES")
	}
	for _, server := range slices.Sorted(maps.Keys(clusters)) {
		names := slices.Sorted(maps.Keys(used[server]))
		if list {
			slices.SortStableFunc(names, func(a, b string) int { return len(a) - len(b) })
			summary := strings.Join(names, ",")
			if len(names) > 4 {
				summary = fmt.Sprintf("%s (total %d)", strings.Join(names[:4], ","), len(names))
			}
			fmt.Fprintf(w, "%s\t%s\n", server, summary)
			continue
		}
		if !pattern.Match(server) {
			continue
		}
		cl := clusters[server]
		if c.Name() == "enable-namespaced-mode" {
			limit, _ := c.Flags().GetInt("max-namespace-count")
			if len(names) == 0 || len(names) > limit {
				continue
			}
			cl.data["namespaces"] = strings.Join(names, ",")
			if allow, _ := c.Flags().GetBool("cluster-resources"); allow {
				cl.data["clusterResources"] = "true"
			} else {
				delete(cl.data, "clusterResources")
			}
			fmt.Fprintf(c.OutOrStdout(), "Setting cluster %s namespaces to %v...", server, names)
		} else {
			if cl.data["namespaces"] == "" {
				continue
			}
			delete(cl.data, "namespaces")
			fmt.Fprintf(c.OutOrStdout(), "Disabling namespaced mode for cluster %s...", server)
		}
		dry, _ := c.Flags().GetBool("dry-run")
		if dry {
			fmt.Fprintln(c.OutOrStdout(), "done (dry run)")
			continue
		}
		if err := cl.saveNamespaces(c, k); err != nil {
			return err
		}
		fmt.Fprintln(c.OutOrStdout(), "done")
	}
	return w.Flush()
}

func clusterSecretName(server string) (string, error) {
	u, err := url.ParseRequestURI(server)
	if err != nil {
		return "", err
	}
	host := u.Hostname()
	if ip, err := netip.ParseAddr(host); err == nil {
		host = ip.String()
	}
	h := fnv.New32a()
	fmt.Fprint(h, server)
	return fmt.Sprintf("cluster-%s-%d", strings.ReplaceAll(strings.ToLower(host), ":", "-"), h.Sum32()), nil
}

func (cl *kubeCluster) saveNamespaces(c *cobra.Command, k adminKube) error {
	client := k.namespaced(kubeSecrets)
	create := cl.secret == nil
	if create {
		name, err := clusterSecretName(cl.server)
		if err != nil {
			return err
		}
		cl.secret = &unstructured.Unstructured{Object: map[string]any{"apiVersion": "v1", "kind": "Secret"}}
		cl.secret.SetName(name)
		cl.secret.SetNamespace(k.namespace)
		cl.secret.SetLabels(map[string]string{"argocd.argoproj.io/secret-type": "cluster"})
		cl.secret.SetAnnotations(map[string]string{"managed-by": "argocd.argoproj.io"})
	}
	values := map[string]string{}
	for key, v := range cl.data {
		values[key] = base64.StdEncoding.EncodeToString([]byte(v))
	}
	if err := unstructured.SetNestedStringMap(cl.secret.Object, values, "data"); err != nil {
		return err
	}
	if create {
		_, err := client.Create(c.Context(), cl.secret, meta.CreateOptions{})
		return err
	}
	_, err := client.Update(c.Context(), cl.secret, meta.UpdateOptions{})
	return err
}

func (cl *kubeCluster) kubeconfig(k adminKube) (*kcfg.Config, error) {
	var spec struct {
		Username, Password, BearerToken, ProxyURL string
		TLSClientConfig                           struct {
			Insecure                  bool
			ServerName                string
			CAData, CertData, KeyData []byte
		}
		AWSAuthConfig      *struct{ ClusterName, RoleARN, Profile string }
		ExecProviderConfig *struct {
			Command, APIVersion, InstallHint string
			Args                             []string
			Env                              map[string]string
			ProvideClusterInfo               bool
			Config                           json.RawMessage
		}
	}
	if config := cl.data["config"]; config != "" {
		if err := json.Unmarshal([]byte(config), &spec); err != nil {
			return nil, errors.New("invalid registered cluster configuration")
		}
	}
	tls := spec.TLSClientConfig
	cluster := &kcfg.Cluster{Server: cl.server, InsecureSkipTLSVerify: tls.Insecure, TLSServerName: tls.ServerName, CertificateAuthorityData: tls.CAData, ProxyURL: spec.ProxyURL}
	user := &kcfg.AuthInfo{Username: spec.Username, Password: spec.Password, Token: spec.BearerToken, ClientCertificateData: tls.CertData, ClientKeyData: tls.KeyData}
	if cl.server == localKubeServer {
		var cfg *rest.Config
		var err error
		if fake, _ := strconv.ParseBool(os.Getenv("ARGOCD_FAKE_IN_CLUSTER")); fake {
			cfg, err = k.config.ClientConfig()
		} else {
			cfg, err = rest.InClusterConfig()
		}
		if err != nil {
			return nil, err
		}
		cluster.Server, cluster.CertificateAuthority, cluster.InsecureSkipTLSVerify, cluster.TLSServerName, cluster.CertificateAuthorityData = cfg.Host, cfg.CAFile, cfg.Insecure, cfg.ServerName, cfg.CAData
		if user.Username == "" && user.Password == "" && user.Token == "" {
			user = &kcfg.AuthInfo{Username: cfg.Username, Password: cfg.Password, Token: cfg.BearerToken, TokenFile: cfg.BearerTokenFile, ClientCertificate: cfg.CertFile, ClientKey: cfg.KeyFile, ClientCertificateData: cfg.CertData, ClientKeyData: cfg.KeyData, Exec: cfg.ExecProvider}
		}
	} else if aws := spec.AWSAuthConfig; aws != nil {
		args := []string{"aws", "--cluster-name", aws.ClusterName}
		if aws.RoleARN != "" {
			args = append(args, "--role-arn", aws.RoleARN)
		}
		if aws.Profile != "" {
			args = append(args, "--profile", aws.Profile)
		}
		user = &kcfg.AuthInfo{Exec: &kcfg.ExecConfig{Command: "argocd-k8s-auth", APIVersion: "client.authentication.k8s.io/v1beta1", Args: args, InteractiveMode: kcfg.NeverExecInteractiveMode}, ClientCertificateData: tls.CertData, ClientKeyData: tls.KeyData}
	} else if e := spec.ExecProviderConfig; e != nil {
		exec := &kcfg.ExecConfig{Command: e.Command, APIVersion: e.APIVersion, Args: e.Args, InstallHint: e.InstallHint, ProvideClusterInfo: e.ProvideClusterInfo, InteractiveMode: kcfg.NeverExecInteractiveMode}
		for _, name := range slices.Sorted(maps.Keys(e.Env)) {
			exec.Env = append(exec.Env, kcfg.ExecEnvVar{Name: name, Value: e.Env[name]})
		}
		if len(e.Config) > 0 && string(e.Config) != "null" {
			cluster.Extensions = map[string]runtime.Object{"client.authentication.k8s.io/exec": &runtime.Unknown{Raw: e.Config, ContentType: runtime.ContentTypeJSON}}
		}
		user = &kcfg.AuthInfo{Exec: exec, ClientCertificateData: tls.CertData, ClientKeyData: tls.KeyData}
	}
	if user.Exec == nil && user.Username == "" && user.Password == "" && user.Token == "" && user.TokenFile == "" && user.ClientCertificate == "" && len(user.ClientCertificateData) == 0 {
		user.TokenFile = "/var/run/secrets/kubernetes.io/serviceaccount/token"
	}
	host := cluster.Server
	return &kcfg.Config{CurrentContext: host, Clusters: map[string]*kcfg.Cluster{host: cluster}, AuthInfos: map[string]*kcfg.AuthInfo{host: user}, Contexts: map[string]*kcfg.Context{host: {Cluster: host, AuthInfo: host, Namespace: k.namespace}}}, nil
}
