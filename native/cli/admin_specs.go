package commands

import (
	"bytes"
	"errors"
	"fmt"
	"hash/fnv"
	"os"
	"strings"

	"github.com/spf13/cobra"
)

func addNativeAdminSpecs(root *cobra.Command) {
	addAdminAppSpec(root)
	for _, kind := range []string{"repo", "proj"} {
		parent := nativeGroup(root, "admin "+kind)
		// Use the same option parser as the remote create operation for manifest generation.
		c := &cobra.Command{Use: "generate-spec PROJECT", Short: "Generate an Argo CD project manifest", Args: cobra.MaximumNArgs(1), Annotations: map[string]string{"product": "true"}}
		c.Flags().StringP("output", "o", "yaml", "Manifest format (json or yaml)")
		if kind == "repo" {
			c.Use = "generate-spec REPOURL"
			c.Short = "Generate a repository Secret manifest"
			c.Args = cobra.ExactArgs(1)
			fields := repoAddFields(false)
			addRepoOptions(c, fields)
			c.RunE = func(c *cobra.Command, args []string) error {
				opts, err := repoOptions(c, args[0], fields, false)
				if err != nil {
					return err
				}
				content := map[string]string{"url": args[0]}
				for k, v := range opts {
					if v != "" && v != false && v != int64(0) {
						content[k] = fmt.Sprint(v)
					}
				}
				hash := fnv.New32a()
				fmt.Fprint(hash, args[0], content["project"])
				meta := map[string]any{"name": fmt.Sprintf("repo-%d", hash.Sum32()), "annotations": map[string]string{"managed-by": "argocd.argoproj.io"}, "labels": map[string]string{"argocd.argoproj.io/secret-type": "repository"}}
				mode, _ := c.Flags().GetString("output")
				return writeNativeObject(c, map[string]any{"kind": "Secret", "apiVersion": "v1", "metadata": meta, "stringData": content}, mode)
			}
		} else {
			addProjectSpecOptions(c)
			c.Flags().StringP("file", "f", "", "Input file, URL, or - for stdin")
			c.Flags().BoolP("inline", "i", false, "Write to the input file and keep a .back copy")
			c.RunE = func(c *cobra.Command, args []string) error {
				file, _ := c.Flags().GetString("file")
				inline, _ := c.Flags().GetBool("inline")
				if inline && (file == "" || file == "-" || strings.Contains(file, "://")) {
					return errors.New("--inline requires a local --file")
				}
				var original []byte
				if inline {
					var err error
					original, err = os.ReadFile(file)
					if err != nil {
						return err
					}
				}
				obj, _, err := projectSpec(c, args, nil, true, original)
				if err != nil {
					return err
				}
				cleanGeneratedManifest(obj)
				return writeGeneratedSpec(c, obj, file, original)
			}
		}
		if old, _, _ := parent.Find([]string{c.Name()}); old != parent {
			parent.RemoveCommand(old)
		}
		parent.AddCommand(c)
	}
}

func cleanGeneratedManifest(obj map[string]any) {
	meta, _ := obj["metadata"].(map[string]any)
	delete(meta, "namespace")
	delete(meta, "creationTimestamp")
	delete(obj, "status")
}

func writeGeneratedSpec(c *cobra.Command, obj any, file string, original []byte) error {
	mode, _ := c.Flags().GetString("output")
	if original == nil {
		return writeNativeObject(c, obj, mode)
	}
	var rendered bytes.Buffer
	out := c.OutOrStdout()
	c.SetOut(&rendered)
	err := writeNativeObject(c, obj, mode)
	c.SetOut(out)
	if err != nil {
		return err
	}
	old, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	if !bytes.Equal(original, old) {
		return errors.New("input manifest changed during generation")
	}
	if err := productWrite(file+".back", original); err != nil {
		return err
	}
	return productWrite(file, rendered.Bytes())
}
