// The distribution runs only the CLI and the two credential helpers used by Git and Kubernetes.
package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"

	askpass "github.com/argoproj/argo-cd/v3/cmd/argocd-git-ask-pass/commands"
	kubeauth "github.com/argoproj/argo-cd/v3/cmd/argocd-k8s-auth/commands"
	cli "github.com/argoproj/argo-cd/v3/cmd/argocd/commands"
	"github.com/argoproj/argo-cd/v3/common"
	"github.com/argoproj/argo-cd/v3/util/log"
	"github.com/spf13/cobra"
	"k8s.io/klog/v2"
)

func main() {
	klog.SetLogger(log.NewLogrusLogger(log.NewWithCurrentConfig()))
	name := os.Getenv("ARGOCD_BINARY_NAME")
	if name == "" {
		name = filepath.Base(os.Args[0])
	}
	var root *cobra.Command
	switch name {
	case common.CommandGitAskPass:
		root = askpass.NewCommand()
	case common.CommandK8sAuth:
		root = kubeauth.NewCommand()
	default:
		root = newRoot()
	}
	root.SilenceErrors = true
	root.SilenceUsage = true
	cmd, err := root.ExecuteC()
	if err == nil {
		return
	}
	if code := cli.ProductCommandError(cmd, err); code != 0 {
		os.Exit(code)
	}
	message, err := cli.NewDefaultPluginHandler().HandleCommandExecutionError(err, true, os.Args)
	if err != nil {
		fmt.Fprint(os.Stdout, message)
		var child *exec.ExitError
		if errors.As(err, &child) {
			os.Exit(child.ExitCode())
		}
		os.Exit(1)
	}
}
