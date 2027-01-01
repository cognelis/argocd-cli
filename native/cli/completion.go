package commands

import (
	"bufio"
	"bytes"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"golang.org/x/term"
)

//go:embed completion.tsv
var productLexicon string

func productConfigSet(store *productStore) *cobra.Command {
	var migrate, plain bool
	cmd := productCmd("set SETTING VALUE", "Change a configuration setting", 2, func(c *cobra.Command, a []string) error {
		switch a[0] {
		case "credential-store":
			if !slices.Contains(credentialStores(), a[1]) {
				return productUsage("choose a credential store from " + strings.Join(credentialStores(), ", "))
			}
			if a[1] == "file" && !plain {
				if !term.IsTerminal(int(os.Stdin.Fd())) {
					return productUsage("confirm plaintext credential storage with --allow-plaintext")
				}
				fmt.Fprint(c.ErrOrStderr(), "Store credentials as plaintext in private files? [y/N] ")
				answer, err := bufio.NewReader(c.InOrStdin()).ReadString('\n')
				if err != nil || !strings.EqualFold(strings.TrimSpace(answer), "y") {
					return errors.New("credential store change cancelled")
				}
			}
			n, err := store.migrate(a[1], migrate)
			if err != nil {
				return err
			}
			return productOutput(c, map[string]any{"credentialStore": a[1], "migrated": n})
		case "default-profile":
			if migrate || plain {
				return productUsage("unexpected credential-store option")
			}
			if err := store.use(a[1]); err != nil {
				return err
			}
			return productOutput(c, map[string]*string{"current": productCurrent(a[1])})
		case "language":
			if migrate || plain || a[1] != "zh" && a[1] != "en" {
				return productUsage("choose language en or zh")
			}
			if err := store.locked(func(st *productSelection) error { st.Language = a[1]; return store.save(st) }); err != nil {
				return err
			}
			return productOutput(c, map[string]string{"language": a[1]})
		default:
			return productUsage("choose language or credential-store")
		}
	})
	cmd.Long = "Set the default profile, language or credential store (" + strings.Join(credentialStores(), ", ") + ")."
	cmd.Flags().BoolVar(&migrate, "migrate", false, "Move existing profiles to the selected backend")
	cmd.Flags().BoolVar(&plain, "allow-plaintext", false, "Allow private files containing plaintext credentials")
	return cmd
}
func productCompletion(c *cobra.Command, store *productStore) {
	c.Use = "completion SHELL"
	c.Short = "Generate shell completions"
	c.Long = "Generate shell completions for bash, zsh, fish, powershell or elvish."
	c.Example = "  source <(argocd-cli completion zsh)"
	c.Args = productArgs(cobra.ExactArgs(1))
	c.RunE = func(c *cobra.Command, a []string) error {
		var buf bytes.Buffer
		var err error
		root := c.Root()
		switch a[0] {
		case "bash":
			err = root.GenBashCompletionV2(&buf, true)
		case "fish":
			err = root.GenFishCompletion(&buf, true)
		case "powershell":
			err = root.GenPowerShellCompletionWithDesc(&buf)
		case "zsh":
			err = root.GenZshCompletion(&buf)
			// Execute completion with an argument array so paths retain their shell boundaries.
			script := buf.String()
			start := strings.Index(script, "    # Prepare the command to obtain completions")
			end := strings.Index(script, "_debug \"completion output")
			if end >= 0 {
				end = strings.LastIndex(script[:end], "\n") + 1
			}
			if start < 0 || end < start {
				return errors.New("unsupported Cobra zsh template")
			}
			prefix := ""
			if c.Flags().Changed("config-file") {
				prefix = "ARGOCD_CLI_CONFIG='" + strings.ReplaceAll(store.Path, "'", "'\\''") + "' "
			}
			script = script[:start] + "    out=$(" + prefix + "command \"${words[1]}\" __complete \"${(@Q)words[2,CURRENT]}\" 2>/dev/null)\n" + script[end:]
			script = strings.Replace(script, `words=("${=words[1,CURRENT]}")`, `words=("${(@)words[1,CURRENT]}")`, 1)
			buf.Reset()
			buf.WriteString(script)
		case "elvish":
			buf.WriteString("use str\nset edit:completion:arg-completer[argocd-cli] = {|@words|\n  argocd-cli __completeNoDesc $@words[1..] 2>/dev/null | each {|line| if (not (str:has-prefix $line ':')) { put $line } }\n}\n")
		default:
			return productUsage("choose bash, zsh, fish, powershell or elvish")
		}
		if err != nil {
			return err
		}
		return productBytes(c, buf.Bytes())
	}
}
func productCompleting() bool {
	return len(os.Args) > 1 && (os.Args[1] == cobra.ShellCompRequestCmd || os.Args[1] == cobra.ShellCompNoDescRequestCmd)
}
func productCompletions(root *cobra.Command, store *productStore) {
	// Cobra builds its hidden completion command after the root constructor returns.
	lookup := *store
	completing := productCompleting()
	if completing {
		args := os.Args[2:]
		for i, word := range args {
			if word == "--config-file" && i+1 < len(args) {
				lookup.Path = args[i+1]
			} else if strings.HasPrefix(word, "--config-file=") {
				lookup.Path = strings.TrimPrefix(word, "--config-file=")
			}
		}
	}
	column := 2
	if completing {
		if st, err := lookup.state(); err == nil && st.Language == "zh" {
			column = 3
		}
	}
	descriptions := map[string]string{}
	for _, line := range strings.Split(productLexicon, "\n") {
		f := strings.Split(line, "\t")
		if len(f) == 4 {
			descriptions[f[0]+" "+f[1]] = f[column]
		}
	}
	enums := func(group string, values ...string) cobra.CompletionFunc {
		return func(_ *cobra.Command, _ []string, word string) ([]string, cobra.ShellCompDirective) {
			var out []string
			for _, v := range values {
				if strings.HasPrefix(v, word) {
					d := descriptions[group+" "+v]
					if d != "" {
						v += "\t" + d
					}
					out = append(out, v)
				}
			}
			return out, cobra.ShellCompDirectiveNoFileComp
		}
	}
	names := func(_ *cobra.Command, _ []string, word string) ([]string, cobra.ShellCompDirective) {
		st, err := lookup.state()
		var out []string
		if err == nil {
			for _, n := range st.names() {
				if strings.HasPrefix(n, word) {
					out = append(out, n)
				}
			}
		}
		return out, cobra.ShellCompDirectiveNoFileComp
	}
	_ = root.RegisterFlagCompletionFunc("profile", names)
	root.InitDefaultHelpCmd()
	help, _, _ := root.Find([]string{"help"})
	help.Args = func(_ *cobra.Command, args []string) error {
		_, rest, err := root.Find(args)
		if err != nil || len(rest) > 0 {
			return productUsage("unknown help topic: " + strings.Join(args, " "))
		}
		return nil
	}
	var visit func(*cobra.Command)
	visit = func(c *cobra.Command) {
		c.InitDefaultHelpFlag()
		if completing && c.Parent() != nil {
			group := c.Parent().Name()
			if c.Parent() == root {
				group = "root"
			}
			if desc := descriptions[group+" "+c.Name()]; desc != "" {
				c.Short = desc
			}
		}
		flags := func(f *pflag.Flag) {
			if completing {
				if d := descriptions["flags --"+f.Name]; d != "" {
					f.Usage = d
				}
			}
		}
		c.LocalNonPersistentFlags().VisitAll(flags)
		c.PersistentFlags().VisitAll(flags)
		if c.Annotations["product"] == "true" {
			for name, fn := range map[string]cobra.CompletionFunc{"output": enums("output", "auto", "json", "raw", "text", "table"), "target": enums("target", skillTargetNames()...), "skill-target": enums("target", append(skillTargetNames(), "none")...), "language": enums("language", "en", "zh")} {
				if c.Flags().Lookup(name) != nil {
					_ = c.RegisterFlagCompletionFunc(name, fn)
				}
			}
			if c.Name() == "set" {
				c.ValidArgsFunction = func(cmd *cobra.Command, args []string, w string) ([]string, cobra.ShellCompDirective) {
					switch {
					case len(args) == 0:
						return enums("config.set", "credential-store", "default-profile", "language")(cmd, args, w)
					case len(args) == 1 && args[0] == "default-profile":
						return names(cmd, args, w)
					case len(args) == 1 && args[0] == "language":
						return enums("language", "en", "zh")(cmd, args, w)
					case len(args) == 1 && args[0] == "credential-store":
						return enums("credential-store", credentialStores()...)(cmd, args, w)
					}
					return nil, cobra.ShellCompDirectiveNoFileComp
				}
			}
			if c.Name() == "use" || c.Name() == "remove" || c.Name() == "show" && c.Parent().Name() == "profile" {
				c.ValidArgsFunction = names
			}
			if c.Name() == "completion" {
				c.ValidArgsFunction = enums("shell", "bash", "elvish", "fish", "powershell", "zsh")
			}
		}
		for _, child := range c.Commands() {
			visit(child)
		}
	}
	visit(root)
}
