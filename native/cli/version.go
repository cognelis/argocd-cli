package commands

import (
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

func upstreamVersionRequested(flags *pflag.FlagSet) bool {
	upstream, _ := flags.GetBool("upstream")
	return upstream || flags.Changed("client")
}

func NewProductVersion() *cobra.Command {
	cmd := &cobra.Command{Use: "version", Short: "Print the argocd-cli package version", Args: productArgs(cobra.NoArgs),
		Example:     "  argocd-cli version\n  argocd-cli version -o json\n  argocd-cli version --client\n  argocd-cli --profile test version --upstream",
		Annotations: map[string]string{"native-action": "true"}}
	f := cmd.Flags()
	f.Bool("upstream", false, "Show the upstream Argo CD client and server versions")
	f.Bool("client", false, "Show only the upstream Argo CD client version")
	f.Bool("short", false, "Print just the version number")
	productFormatFlags(f, "Output format (auto, text, table, raw, wide, short, json or yaml)")
	f.String("out-file", "", "Atomically write the package version to a file")
	// Upstream accepts repeated flags. The mode is known only after all flags are parsed.
	var duplicate bool
	f.VisitAll(func(f *pflag.Flag) { f.Value = &productOnce{Value: f.Value, deferredDuplicate: &duplicate} })
	cmd.PreRunE = func(c *cobra.Command, _ []string) error {
		if duplicate && !upstreamVersionRequested(c.Flags()) {
			return productUsage("option specified multiple times")
		}
		return nil
	}
	return cmd
}

func configureVersion(cmd *cobra.Command, resolve endpointResolver) {
	cmd.RunE = func(c *cobra.Command, _ []string) error {
		format, _ := c.Flags().GetString("output")
		short, _ := c.Flags().GetBool("short")
		if c.Flags().Changed("out-file") {
			path, _ := c.Flags().GetString("out-file")
			if path == "" {
				return productUsage("--out-file requires a path")
			}
		}
		if !upstreamVersionRequested(c.Flags()) {
			switch format {
			case "", "auto", "text", "table", "json", "raw", "short", "wide", "yaml":
			default:
				return productUsage("unknown output format: " + format)
			}
			jsonFlag, _ := c.Flags().GetBool("json")
			raw, _ := c.Flags().GetBool("raw")
			if !jsonFlag && !raw && format != "raw" && format != "json" {
				switch {
				case format == "yaml":
					return productBytes(c, []byte("argocd-cli: "+productVersion+"\n"))
				case short || format == "short":
					return productBytes(c, []byte(productVersion+"\n"))
				case format == "wide" || productFormat(c.Flags(), c.OutOrStdout()) == "text":
					return productBytes(c, []byte("argocd-cli: "+productVersion+"\n"))
				}
			}
			return productOutput(c, map[string]string{"version": productVersion})
		}
		if c.Flags().Changed("out-file") || c.Flags().Changed("raw") {
			return productUsage("--raw and --out-file apply only to the package version")
		}
		if jsonFlag, _ := c.Flags().GetBool("json"); jsonFlag {
			format = "json"
		}
		structured := format == "json" || format == "yaml"
		if !structured && format != "" && format != "short" && format != "wide" {
			return fmt.Errorf("unknown output format: %s", format)
		}
		short = short || format == "short"
		w := c.OutOrStdout()
		client := productReferenceVersion()
		data := map[string]any{"client": client}
		if short {
			data["client"] = map[string]string{"argocd": client["Version"]}
		}
		if !structured {
			printProductVersion(w, "argocd", client, short)
		}
		only, _ := c.Flags().GetBool("client")
		if !only {
			seconds, _ := c.Flags().GetInt("timeout-seconds")
			ctx, cancel := context.WithTimeout(c.Context(), time.Duration(seconds)*time.Second)
			defer cancel()
			c.SetContext(ctx)
			p, err := resolve(c)
			if err != nil {
				return err
			}
			defer p.client.Close()
			server, err := p.client.Version(ctx, p.token)
			if err != nil {
				return err
			}
			data["server"] = server
			if short {
				data["server"] = map[string]string{"argocd-server": server["Version"]}
			}
			if !structured {
				printProductVersion(w, "argocd-server", server, short)
			}
		}
		if structured {
			return writeNativeObject(c, data, format)
		}
		return nil
	}
}

func printProductVersion(w io.Writer, name string, details map[string]string, short bool) {
	fmt.Fprintf(w, "%s: %s\n", name, details["Version"])
	if short {
		return
	}
	fields := []string{"BuildDate", "GitCommit", "GitTreeState", "GitTag", "GoVersion", "Compiler", "Platform", "ExtraBuildInfo"}
	if name == "argocd-server" {
		fields = append(fields, "KustomizeVersion", "HelmVersion", "KubectlVersion", "JsonnetVersion")
	}
	for _, key := range fields {
		v, ok := details[key]
		if v == "" && !(ok && name == "argocd" && (key == "BuildDate" || key == "GitCommit" || key == "GitTreeState")) {
			continue
		}
		label := key
		if key != "GoVersion" && strings.HasSuffix(key, "Version") {
			label = strings.TrimSuffix(key, "Version") + " Version"
		}
		fmt.Fprintf(w, "  %s: %s\n", label, v)
	}
}
