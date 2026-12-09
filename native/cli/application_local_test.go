package commands

import (
	"context"
	"github.com/spf13/cobra"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestLocalManifestGenerators(t *testing.T) {
	for _, kind := range []string{"directory", "helm", "kustomize"} {
		t.Run(kind, func(t *testing.T) {
			repo := t.TempDir()
			write := func(name, body string) {
				path := filepath.Join(repo, name)
				if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(body), 0600); err != nil {
					t.Fatal(err)
				}
			}
			root, err := os.OpenRoot(repo)
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			r := localAppRenderer{root: root, appPath: filepath.Join(repo, "app"), dir: "app", instance: "demo", namespace: "delivery", env: map[string]string{"ARGOCD_APP_NAME": "demo"}}
			r.settings.AppLabelKey = "app.kubernetes.io/instance"
			r.settings.TrackingMethod = "annotation+label"
			c := &cobra.Command{}
			c.SetContext(context.Background())
			expected := "demo"
			switch kind {
			case "directory":
				write("app/main.jsonnet", "local cfg = import 'base.libsonnet'; [cfg + {metadata: {name: std.extVar('name')}}]")
				write("lib/base.libsonnet", "{apiVersion:'v1',kind:'ConfigMap'}")
				write("app/sub/skip.yaml", "apiVersion: v1\nkind: Secret\nmetadata: {name: skip}\n")
				r.source.Directory = &appDirectorySource{Recurse: true, Exclude: "sub/*"}
				r.source.Directory.Jsonnet.Libs = []string{"lib"}
				r.source.Directory.Jsonnet.ExtVars = []appJsonnetVar{{Name: "name", Value: "$ARGOCD_APP_NAME"}}
			case "helm":
				if _, err := exec.LookPath("helm"); err != nil {
					t.Skip("helm executable unavailable")
				}
				write("app/Chart.yaml", "apiVersion: v2\nname: example\nversion: 0.1.0\n")
				write("app/templates/resource.yaml", "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: {{ .Values.resource }}\n")
				r.source.Helm = &appHelmSource{Values: "resource: demo"}
			case "kustomize":
				if _, err := exec.LookPath("kustomize"); err != nil {
					t.Skip("kustomize executable unavailable")
				}
				write("app/kustomization.yaml", "resources: [../base]\n")
				write("base/kustomization.yaml", "resources: [resource.yaml]\n")
				write("base/resource.yaml", "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: demo}\n")
				r.source.Kustomize = &appKustomizeSource{NamePrefix: "test-", CommonLabels: map[string]string{"env": "dev"}}
				expected = "test-demo"
			}
			docs, err := r.render(c)
			if err != nil {
				t.Fatal(err)
			}
			if len(docs) != 1 || manifestRef(docs[0]).Name != expected {
				t.Fatalf("incorrect %s output", kind)
			}
			meta := docs[0]["metadata"].(map[string]any)
			if meta["annotations"].(map[string]any)["argocd.argoproj.io/tracking-id"] != "demo:/ConfigMap:delivery/"+expected {
				t.Fatal("wrong tracking identity")
			}
			if kind == "kustomize" {
				b, err := os.ReadFile(filepath.Join(repo, "app/kustomization.yaml"))
				if err != nil || string(b) != "resources: [../base]\n" {
					t.Fatal("modified source kustomization")
				}
			}
			if kind == "directory" {
				external := filepath.Join(t.TempDir(), "outside")
				if err := os.WriteFile(external, []byte("not part of the repo"), 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(external, filepath.Join(repo, "app/out.libsonnet")); err != nil {
					t.Fatal(err)
				}
				write("app/main.jsonnet", "importstr 'out.libsonnet'")
				if _, err := r.render(c); err == nil || strings.Contains(err.Error(), "not part of the repo") {
					t.Fatal("unsafe Jsonnet import")
				}
			}
		})
	}
}
