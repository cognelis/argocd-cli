package commands

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/cognelis/argocd-cli/native/api"
	"github.com/cognelis/argocd-cli/native/engine"
	"github.com/spf13/cobra"
	meta "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/yaml"
)

func engineOptions(c *cobra.Command, config clientcmd.ClientConfig) (engine.Options, error) {
	var opts engine.Options
	var err error
	opts.Kube, err = config.ClientConfig()
	if err != nil {
		return opts, err
	}
	opts.Namespace, _, err = config.Namespace()
	if err != nil {
		return opts, err
	}
	if c.Flags().Changed("repo-server-name") || os.Getenv("ARGOCD_REPO_SERVER_NAME") != "" {
		opts.RepoName, _ = c.Flags().GetString("repo-server-name")
	}
	opts.RedisName = componentName(c, "redis-name", "argocd-redis")
	opts.RedisProxy = componentName(c, "redis-haproxy-name", "argocd-redis-ha-haproxy")
	opts.RedisCompression = componentName(c, "redis-compress", "gzip")
	opts.Forward = func(ctx context.Context, port int, selectors ...string) (int, func(), error) {
		local, _, stop, err := openKubeForward(ctx, opts.Kube, opts.Namespace, "127.0.0.1", 0, port, selectors...)
		return local, stop, err
	}
	return opts, nil
}

func coreProfileEndpoint(c *cobra.Command) (*profileAPI, error) {
	return boundCoreEndpoint(c, nil)
}

func boundCoreEndpoint(c *cobra.Command, server map[string]any) (*profileAPI, error) {
	cfg := boundKubeConfig(c, server)
	opts, err := engineOptions(c, cfg)
	if err != nil {
		return nil, err
	}
	backend, err := engine.Load()
	if err != nil {
		return nil, err
	}
	opts.Host = "127.0.0.1"
	addr, closeServer, err := backend.Start(c.Context(), opts)
	if err != nil {
		return nil, err
	}
	client, err := api.New(api.Server{Address: addr, Plaintext: true})
	if err != nil {
		closeServer()
		return nil, err
	}
	client.OnClose(closeServer)
	return &profileAPI{client, ""}, nil
}

func addAdminEngine(root *cobra.Command) {
	admin := nativeGroup(root, "admin")
	dash := &cobra.Command{Use: "dashboard", Short: "Start the Argo CD dashboard locally using Kubernetes credentials", Args: cobra.NoArgs}
	dash.Flags().Int("port", 8080, "Local dashboard port")
	dash.Flags().String("address", "localhost", "Dashboard listen address")
	addAdminKubeOperation(admin, dash, func(c *cobra.Command, _ []string, k adminKube) error {
		opts, err := engineOptions(c, k.config)
		if err != nil {
			return err
		}
		opts.Host, _ = c.Flags().GetString("address")
		opts.Port, _ = c.Flags().GetInt("port")
		if opts.Port < 0 || opts.Port > 65535 {
			return errors.New("invalid dashboard port")
		}
		ctx, cancel := signal.NotifyContext(c.Context(), os.Interrupt, syscall.SIGTERM)
		defer cancel()
		if engine.Local == nil {
			return forwardDashboard(ctx, c, opts)
		}
		address, shutdown, err := engine.Local.Start(ctx, opts)
		if err != nil {
			return err
		}
		defer shutdown()
		fmt.Fprintf(c.OutOrStdout(), "Argo CD UI is available at http://%s\n", address)
		<-ctx.Done()
		return nil
	})
	group := nativeGroup(root, "admin app")
	cmd := &cobra.Command{Use: "get-reconcile-results PATH", Short: "Write application reconciliation results to a file", Args: cobra.ExactArgs(1)}
	f := cmd.Flags()
	f.String("repo-server", "", "Repository server address for fresh comparisons")
	f.String("l", "", "Application label selector")
	f.String("application", "", "Select one Application by name in the selected namespace")
	f.String("o", "yaml", "Output format (yaml or json)")
	f.Bool("refresh", false, "Recalculate application reconciliation")
	f.Bool("server-side-diff", false, "Use server-side diff for fresh comparisons")
	f.Duration("ignore-normalizer-jq-execution-timeout", time.Second, "Time limit for each ignore rule")
	addAdminKubeOperation(group, cmd, func(c *cobra.Command, args []string, k adminKube) error {
		format, _ := f.GetString("o")
		if format != "json" && format != "yaml" {
			return errors.New("expected yaml or json output")
		}
		selector, _ := f.GetString("l")
		selection := meta.ListOptions{LabelSelector: selector}
		if f.Changed("application") {
			name, _ := f.GetString("application")
			if len(validation.IsDNS1123Subdomain(name)) != 0 {
				return errors.New("--application requires a valid Kubernetes object name")
			}
			selection.FieldSelector = fields.OneTermEqualSelector("metadata.name", name).String()
		}
		refresh, _ := f.GetBool("refresh")
		var report []byte
		var err error
		if refresh {
			opts, err := engineOptions(c, k.config)
			if err != nil {
				return err
			}
			if f.Changed("loglevel") {
				opts.LogLevel, _ = f.GetString("loglevel")
			}
			backend, err := engine.Load()
			if err != nil {
				return err
			}
			address, _ := f.GetString("repo-server")
			ssd, _ := f.GetBool("server-side-diff")
			timeout, _ := f.GetDuration("ignore-normalizer-jq-execution-timeout")
			if timeout <= 0 {
				return errors.New("ignore normalizer timeout must be positive")
			}
			report, err = backend.Compare(c.Context(), opts, address, selection, ssd, timeout)
			if err != nil {
				return err
			}
		} else {
			apps, err := listKubeResourcesWithOptions(c.Context(), k.namespaced(kubeApplications), selection)
			if err != nil {
				return err
			}
			if selection.FieldSelector != "" && len(apps) == 0 {
				return fmt.Errorf("no application matches %s and the supplied labels", selection.FieldSelector)
			}
			var items []map[string]any
			for _, app := range apps {
				health, _, err := unstructured.NestedString(app.Object, "status", "health", "status")
				if err != nil {
					return err
				}
				sync, _, err := unstructured.NestedMap(app.Object, "status", "sync")
				if err != nil {
					return err
				}
				if sync == nil {
					sync = map[string]any{}
				}
				if sync["status"] == nil {
					sync["status"] = ""
				}
				if sync["comparedTo"] == nil {
					sync["comparedTo"] = map[string]any{"source": map[string]any{"repoURL": ""}, "destination": map[string]any{}}
				}
				conditions, _, err := unstructured.NestedSlice(app.Object, "status", "conditions")
				if err != nil {
					return err
				}
				items = append(items, map[string]any{"name": app.GetName(), "health": health, "sync": sync, "conditions": conditions})
			}
			report, err = json.Marshal(map[string]any{"applications": items})
			if err != nil {
				return err
			}
		}
		if format == "yaml" {
			report, err = yaml.JSONToYAML(report)
			if err != nil {
				return err
			}
		}
		return productWrite(args[0], report)
	})
}

func coreIdentity(ctx context.Context, cfg productNative, server map[string]any) (productNative, *api.Identity, error) {
	loading := clientcmd.NewDefaultClientConfigLoadingRules()
	loading.ExplicitPath, _ = server["kubeconfig"].(string)
	overrides := &clientcmd.ConfigOverrides{}
	overrides.CurrentContext, _ = server["kube-context"].(string)
	k, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(loading, overrides).ClientConfig()
	if err != nil {
		return cfg, nil, err
	}
	d, err := dynamic.NewForConfig(k)
	if err != nil {
		return cfg, nil, err
	}
	review := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "authentication.k8s.io/v1", "kind": "SelfSubjectReview"}}
	obj, err := d.Resource(schema.GroupVersionResource{Group: "authentication.k8s.io", Version: "v1", Resource: "selfsubjectreviews"}).Create(ctx, review, meta.CreateOptions{})
	if err != nil {
		return cfg, nil, err
	}
	name, _, _ := unstructured.NestedString(obj.Object, "status", "userInfo", "username")
	groups, _, _ := unstructured.NestedStringSlice(obj.Object, "status", "userInfo", "groups")
	if name == "" || name == "system:anonymous" {
		return cfg, nil, errors.New("Kubernetes returned an anonymous identity")
	}
	return cfg, &api.Identity{LoggedIn: true, Username: name, Groups: groups, Issuer: "kubernetes"}, nil
}

func coreKubeConfig(c *cobra.Command) clientcmd.ClientConfig {
	return boundKubeConfig(c, nil)
}

func boundKubeConfig(c *cobra.Command, server map[string]any) clientcmd.ClientConfig {
	loading := clientcmd.NewDefaultClientConfigLoadingRules()
	overrides := &clientcmd.ConfigOverrides{}
	f := c.Flags()
	loading.ExplicitPath, _ = f.GetString("kubeconfig")
	overrides.CurrentContext, _ = f.GetString("kube-context")
	if value, _ := f.GetString("context"); value != "" {
		overrides.CurrentContext = value
	}
	overrides.Context.Namespace, _ = f.GetString("namespace")
	overrides.Context.Cluster, _ = f.GetString("cluster")
	overrides.Context.AuthInfo, _ = f.GetString("user")
	overrides.AuthInfo.Username, _ = f.GetString("username")
	overrides.AuthInfo.Password, _ = f.GetString("password")
	overrides.AuthInfo.Token, _ = f.GetString("token")
	overrides.ClusterInfo.ProxyURL, _ = f.GetString("proxy-url")
	overrides.ClusterInfo.InsecureSkipTLSVerify, _ = f.GetBool("insecure-skip-tls-verify")
	overrides.Timeout, _ = f.GetString("request-timeout")
	if loading.ExplicitPath == "" {
		loading.ExplicitPath, _ = server["kubeconfig"].(string)
	}
	if overrides.CurrentContext == "" {
		overrides.CurrentContext, _ = server["kube-context"].(string)
	}
	if overrides.Context.Namespace == "" {
		overrides.Context.Namespace, _ = server["kube-namespace"].(string)
	}
	return clientcmd.NewNonInteractiveDeferredLoadingClientConfig(loading, overrides)
}
