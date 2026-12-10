package commands

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"

	"github.com/cognelis/argocd-cli/native/api"
	"github.com/spf13/cobra"
)

func productGRPCSession(ctx context.Context, cfg productNative, exchange bool) (productNative, *api.Identity, error) {
	if exchange || cfg.Login != nil {
		return cfg, nil, errors.New("password storage requires a verified HTTPS server")
	}
	binding, err := cfg.selected(cfg.Current)
	if err != nil {
		return cfg, nil, err
	}
	return coreIdentity(ctx, cfg, binding.Servers[0])
}

func NewRoot() *cobra.Command {
	root := &cobra.Command{Use: "argocd-cli", Short: "Operate Argo CD with an isolated profile", SilenceUsage: true, SilenceErrors: true}
	root.PersistentFlags().String("logformat", "json", "Log format (json or text)")
	root.PersistentFlags().String("loglevel", "info", "Logging level (debug, info, warn or error)")
	root.PersistentFlags().Bool("prompts-enabled", false, "Confirm optional interactive actions")
	root.PersistentFlags().String("server-crt", "", "Trust this PEM certificate for the server")
	root.PersistentFlags().Bool("grpc-web", false, "Use gRPC-Web for API calls")
	root.PersistentFlags().String("grpc-web-root-path", "", "Root path of the gRPC-Web ingress")
	root.PersistentFlags().String("config", upstreamConfigPath(), "Path to Argo CD config")
	root.PersistentFlags().String("argocd-context", "", "Argo CD context to use")
	root.PersistentFlags().String("server", os.Getenv("ARGOCD_SERVER"), "Argo CD server address")
	root.PersistentFlags().String("auth-token", os.Getenv("ARGOCD_AUTH_TOKEN"), "Argo CD authentication token")
	root.PersistentFlags().Bool("port-forward", false, "Connect to the Argo CD server through Kubernetes")
	root.PersistentFlags().String("port-forward-namespace", "", "Kubernetes namespace for port forwarding")
	root.PersistentFlags().String("kube-context", "", "Kubernetes context to use")
	for _, flag := range []struct{ name, env, value string }{
		{"server-name", "ARGOCD_SERVER_NAME", "argocd-server"},
		{"repo-server-name", "ARGOCD_REPO_SERVER_NAME", "argocd-repo-server"},
		{"controller-name", "ARGOCD_APPLICATION_CONTROLLER_NAME", "argocd-application-controller"},
		{"redis-name", "ARGOCD_REDIS_NAME", "argocd-redis"},
		{"redis-haproxy-name", "ARGOCD_REDIS_HAPROXY_NAME", "argocd-redis-ha-haproxy"},
		{"redis-compress", "REDIS_COMPRESSION", "gzip"},
	} {
		v := os.Getenv(flag.env)
		if v == "" {
			v = flag.value
		}
		root.PersistentFlags().String(flag.name, v, "Argo CD "+flag.name+" setting")
	}
	root.PersistentFlags().Bool("core", false, "Use the Kubernetes API directly")
	root.PersistentFlags().Bool("plaintext", false, "Disable TLS")
	root.PersistentFlags().Bool("insecure", false, "Skip server certificate verification")
	root.PersistentFlags().String("client-crt", "", "Client certificate file")
	root.PersistentFlags().String("client-crt-key", "", "Client certificate key file")
	root.PersistentFlags().StringSliceP("header", "H", nil, "Additional HTTP request headers")
	root.PersistentFlags().Int("http-retry-max", 0, "Number of connection retries")
	admin := NewProductGroup("admin", "Argo CD administration")
	for _, name := range []string{"logformat", "loglevel"} {
		flag := *root.PersistentFlags().Lookup(name)
		admin.Flags().AddFlag(&flag)
	}
	root.AddCommand(admin)
	root.AddCommand(&cobra.Command{Use: "completion SHELL", Short: "Generate shell completion"})
	root.AddCommand(NewProductGroup("appset", "Manage ApplicationSets"))
	root.AddCommand(NewProductGroup("gpg", "Manage GPG keys used for signature verification"))
	version := NewProductVersion()
	root.AddCommand(version)
	login := &cobra.Command{Use: "login"}
	addProductCommands(root, version, login)
	standaloneKubeFlags(root)
	root.ValidArgsFunction = completeStandalonePlugin
	return root
}

func Run(args []string) int {
	if len(args) == 1 && (args[0] == "--version" || args[0] == "-v" || args[0] == "-V") {
		fmt.Println(productVersion)
		return 0
	}
	root := NewRoot()
	if err := applyStandaloneEnv(root); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	root.SetArgs(args)
	c, err := root.ExecuteC()
	if err == nil {
		return 0
	}
	if len(args) > 0 && c == root && strings.HasPrefix(err.Error(), "unknown command") {
		if p, ok := standalonePlugin(args[0]); ok {
			cmd := exec.Command(p, args[1:]...)
			cmd.Stdin = os.Stdin
			cmd.Stdout = os.Stdout
			cmd.Stderr = os.Stderr
			err = cmd.Run()
			if err == nil {
				return 0
			}
			var child *exec.ExitError
			if errors.As(err, &child) {
				return child.ExitCode()
			}
		} else {
			err = productUsage(err.Error())
		}
	}
	if code := ProductCommandError(c, err, args...); code != 0 {
		return code
	}
	fmt.Fprintln(os.Stderr, err)
	return 1
}

func productReferenceVersion() map[string]string {
	return map[string]string{"Version": "v3.5.0", "GitTag": "v3.5.0", "GitCommit": "e95e1be88a2da6c06bff5c2fe1791e4d233ed810", "GoVersion": runtime.Version(), "Compiler": runtime.Compiler, "Platform": runtime.GOOS + "/" + runtime.GOARCH}
}
