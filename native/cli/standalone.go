package commands

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"

	"github.com/cognelis/argocd-cli/native/api"
	"github.com/spf13/cobra"
)

func productGRPCSession(ctx context.Context, cfg productNative, exchange bool) (productNative, *api.Identity, error) {
	return cfg, nil, errors.New("this profile requires Kubernetes core mode or OIDC session refresh")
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
	root.PersistentFlags().Bool("core", false, "Use the Kubernetes API directly")
	root.PersistentFlags().Bool("plaintext", false, "Disable TLS")
	root.PersistentFlags().Bool("insecure", false, "Skip server certificate verification")
	root.PersistentFlags().String("client-crt", "", "Client certificate file")
	root.PersistentFlags().String("client-crt-key", "", "Client certificate key file")
	root.PersistentFlags().StringSliceP("header", "H", nil, "Additional HTTP request headers")
	root.PersistentFlags().Int("http-retry-max", 0, "Number of connection retries")
	root.AddCommand(&cobra.Command{Use: "completion SHELL", Short: "Generate shell completion"})
	root.AddCommand(NewProductGroup("appset", "Manage ApplicationSets"))
	root.AddCommand(NewProductGroup("gpg", "Manage GPG keys used for signature verification"))
	version := NewProductVersion()
	root.AddCommand(version)
	login := &cobra.Command{Use: "login"}
	addProductCommands(root, version, login, nil, func(*productStore, func() (string, error)) {})
	return root
}

func Run(args []string) int {
	if len(args) == 1 && (args[0] == "--version" || args[0] == "-v" || args[0] == "-V") {
		fmt.Println(productVersion)
		return 0
	}
	root := NewRoot()
	root.SetArgs(args)
	c, err := root.ExecuteC()
	if err == nil {
		return 0
	}
	if code := ProductCommandError(c, err); code != 0 {
		return code
	}
	fmt.Fprintln(os.Stderr, err)
	return 1
}

func productReferenceVersion() map[string]string {
	return map[string]string{"Version": "v3.5.0", "GitTag": "v3.5.0", "GitCommit": "e95e1be88a2da6c06bff5c2fe1791e4d233ed810", "GoVersion": runtime.Version(), "Compiler": runtime.Compiler, "Platform": runtime.GOOS + "/" + runtime.GOARCH}
}
