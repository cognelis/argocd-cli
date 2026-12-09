package commands

import (
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/google/shlex"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"k8s.io/client-go/tools/clientcmd"
)

func standaloneKubeFlags(root *cobra.Command) {
	for _, name := range []string{"account", "app", "appset", "cert", "cluster", "configure", "gpg", "proj", "repo", "repocreds", "version"} {
		c, _, _ := root.Find([]string{name})
		flags := pflag.NewFlagSet(name, pflag.ContinueOnError)
		flags.String("kubeconfig", "", "Kubernetes configuration file")
		clientcmd.BindOverrideFlags(new(clientcmd.ConfigOverrides), flags, clientcmd.RecommendedConfigOverrideFlags(""))
		flags.VisitAll(func(f *pflag.Flag) {
			switch f.Name {
			case "kubeconfig", "cluster", "context", "insecure-skip-tls-verify", "password", "proxy-url", "request-timeout", "token", "user", "username", "namespace":
				if c.Flags().Lookup(f.Name) == nil {
					c.Flags().AddFlag(f)
				}
			}
		})
	}

}

func applyStandaloneEnv(root *cobra.Command) error {
	parts, err := shlex.Split(os.Getenv("ARGOCD_OPTS"))
	if err != nil {
		return errors.New("invalid quoting in ARGOCD_OPTS")
	}
	flags := root.PersistentFlags()
	for i := 0; i < len(parts); i++ {
		key, ok := strings.CutPrefix(parts[i], "--")
		if !ok {
			return errors.New("expected a flag in ARGOCD_OPTS")
		}
		name, value, pair := strings.Cut(key, "=")
		if !pair {
			if i+1 < len(parts) && !strings.HasPrefix(parts[i+1], "--") {
				i++
				value = parts[i]
			} else {
				value = "true"
			}
		}
		f := flags.Lookup(name)
		if f == nil {
			continue
		}
		switch name {
		case "profile", "config-file", "timeout-seconds", "kube-context":
			continue
		}
		if err := f.Value.Set(value); err != nil {
			return errors.New("invalid flag value in ARGOCD_OPTS")
		}
		if name != "auth-token" && name != "header" {
			f.DefValue = f.Value.String()
		}
	}
	return nil
}

func standalonePlugin(name string) (string, bool) {
	if name == "" || name == "cli" || strings.HasPrefix(name, "-") || strings.ContainsAny(name, `/\`) {
		return "", false
	}
	path, err := exec.LookPath("argocd-" + name)
	if err != nil || !filepath.IsAbs(path) {
		return "", false
	}
	return path, true
}
func completeStandalonePlugin(_ *cobra.Command, _ []string, word string) ([]string, cobra.ShellCompDirective) {
	names := map[string]bool{}
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if !filepath.IsAbs(dir) {
			continue
		}
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			name, ok := strings.CutPrefix(e.Name(), "argocd-")
			if !ok || !strings.HasPrefix(name, word) || names[name] {
				continue
			}
			if _, ok := standalonePlugin(name); ok {
				names[name] = true
			}
		}
	}
	return slices.Sorted(maps.Keys(names)), cobra.ShellCompDirectiveNoFileComp
}
