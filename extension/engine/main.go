package main

import (
	"os"
	"path/filepath"

	askpass "github.com/argoproj/argo-cd/v3/cmd/argocd-git-ask-pass/commands"
	kubeauth "github.com/argoproj/argo-cd/v3/cmd/argocd-k8s-auth/commands"
	"github.com/argoproj/argo-cd/v3/common"
	commands "github.com/cognelis/argocd-cli/native/cli"
	"github.com/cognelis/argocd-cli/native/engine"
	"github.com/spf13/cobra"
)

func main() {
	name := os.Getenv("ARGOCD_BINARY_NAME")
	if name == "" {
		name = filepath.Base(os.Args[0])
	}
	var helper *cobra.Command
	switch name {
	case common.CommandGitAskPass:
		helper = askpass.NewCommand()
	case common.CommandK8sAuth:
		helper = kubeauth.NewCommand()
	default:
		engine.Local = localBackend{}
		os.Exit(commands.Run(os.Args[1:]))
	}
	if err := helper.Execute(); err != nil {
		os.Exit(1)
	}
}
