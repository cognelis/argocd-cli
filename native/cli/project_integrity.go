package commands

import (
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"
)

func nativeIntegrityPolicies() []nativeAction {
	var actions []nativeAction
	for _, name := range []string{"list", "add", "update", "delete"} {
		c := &cobra.Command{Use: name + " PROJECT", Short: "Manage Git source integrity policies", Args: cobra.ExactArgs(1)}
		switch name {
		case "update":
			c.Use += " POLICY_ID"
			c.Args = cobra.ExactArgs(2)
		case "delete":
			c.Use += " POLICY_ID..."
			c.Args = cobra.MinimumNArgs(2)
		}
		if name == "update" || name == "delete" {
			c.Flags().BoolP("yes", "y", false, "Skip confirmation")
		}
		if name == "add" || name == "update" {
			c.Flags().String("gpg-mode", "", "GPG verification mode (strict, head or none)")
			for _, flag := range []string{"repo-url", "gpg-key"} {
				c.Flags().StringSlice(flag, nil, "Set "+flag+" values")
				if name == "update" {
					c.Flags().StringSlice("add-"+flag, nil, "Add "+flag+" values")
					c.Flags().StringSlice("delete-"+flag, nil, "Remove "+flag+" values")
				}
			}
		}
		actions = append(actions, nativeAction{c, operateIntegrityPolicy})
	}
	return actions
}

func gpgKeyID(value string) (string, error) {
	if _, err := hex.DecodeString(value); err != nil || (len(value) != 16 && len(value) != 40) {
		return "", errors.New("invalid GnuPG key ID")
	}
	return value[len(value)-16:], nil
}

func operateIntegrityPolicy(c *cobra.Command, args []string, p *profileAPI) error {
	project, err := loadProjectForUpdate(c, p, args[0])
	if err != nil {
		return err
	}
	spec := project["spec"].(map[string]any)
	integrity, _ := spec["sourceIntegrity"].(map[string]any)
	if spec["sourceIntegrity"] != nil && integrity == nil {
		return errors.New("invalid project source integrity configuration")
	}
	git, _ := integrity["git"].(map[string]any)
	if integrity["git"] != nil && git == nil {
		return errors.New("invalid project Git integrity configuration")
	}
	policies, err := ruleEntries(git, "policies")
	if err != nil {
		return err
	}
	if c.Name() != "add" && len(policies) == 0 {
		return fmt.Errorf("no source integrity git policies defined for project %q", args[0])
	}
	if c.Name() == "list" {
		return printIntegrityPolicies(c, policies)
	}
	indices := map[int]bool{}
	index := -1
	for _, arg := range args[1:] {
		index, err = strconv.Atoi(arg)
		if err != nil || index < 0 || index >= len(policies) {
			return fmt.Errorf("invalid policy ID %q (range 0-%d)", arg, len(policies)-1)
		}
		indices[index] = true
	}

	if c.Name() == "delete" {
		keep := make([]any, 0, len(policies)-len(indices))
		for i, policy := range policies {
			if !indices[i] {
				keep = append(keep, policy)
			}
		}
		policies = keep
	} else {
		policy := map[string]any{}
		if index >= 0 {
			var ok bool
			if policy, ok = policies[index].(map[string]any); !ok {
				return errors.New("invalid project integrity policy")
			}
		} else {
			policies = append(policies, policy)
		}
		if err := configureIntegrityPolicy(c, p, policy); err != nil {
			return err
		}
		if c.Name() == "update" {
			if err := printIntegrityPolicies(c, policies); err != nil {
				return err
			}
		}
	}

	if c.Name() != "add" {
		if yes, _ := c.Flags().GetBool("yes"); !yes {
			answer, err := askConfirmation(c, fmt.Sprintf("%s policies %v in project %q? [y/N] ", c.Name(), slices.Sorted(maps.Keys(indices)), args[0]))
			if err != nil {
				return err
			}
			if !answer {
				fmt.Fprintln(c.OutOrStdout(), "Aborted by user.")
				return nil
			}
		}
	}
	if git == nil {
		git = map[string]any{}
	}
	if integrity == nil {
		integrity = map[string]any{}
	}
	spec["sourceIntegrity"], integrity["git"], git["policies"] = integrity, git, policies
	if len(policies) == 0 {
		delete(git, "policies")
		if len(git) == 0 {
			delete(integrity, "git")
		}
		if len(integrity) == 0 {
			delete(spec, "sourceIntegrity")
		}
	}
	if err := p.client.Invoke(c.Context(), projectService+"Update", p.token, map[string]any{"project": project}, nil); err != nil {
		return err
	}
	if c.Name() == "add" {
		return printIntegrityPolicies(c, policies)
	}
	return nil
}

func integrityValue(entry any, repo bool) string {
	if repo {
		obj, _ := entry.(map[string]any)
		value, _ := obj["url"].(string)
		return value
	}
	value, _ := entry.(string)
	if key, err := gpgKeyID(value); err == nil {
		return key
	}
	return value
}

func changeIntegrityValues(c *cobra.Command, obj map[string]any, field, flag string) ([]string, error) {
	items, err := ruleEntries(obj, field)
	if err != nil {
		return nil, err
	}
	f := c.Flags()
	if f.Changed(flag) && (f.Changed("add-"+flag) || f.Changed("delete-"+flag)) {
		return nil, fmt.Errorf("--%s conflicts with incremental changes", flag)
	}
	repo := field == "repos"
	for _, prefix := range []string{"", "delete-", "add-"} {
		if !f.Changed(prefix + flag) {
			continue
		}
		input, _ := f.GetStringSlice(prefix + flag)
		if prefix == "" {
			items = nil
		}
		for _, v := range input {
			if !repo {
				v, err = gpgKeyID(v)
				if err != nil {
					return nil, err
				}
			}
			matches := func(item any) bool { return integrityValue(item, repo) == v }
			if prefix == "delete-" {
				items = slices.DeleteFunc(items, matches)
			} else if prefix == "" || !slices.ContainsFunc(items, matches) {
				var entry any = v
				if repo {
					entry = map[string]any{"url": v}
				}
				items = append(items, entry)
			}
		}
		obj[field] = items
	}
	values := make([]string, 0, len(items))
	for _, item := range items {
		values = append(values, integrityValue(item, repo))
	}
	return values, nil
}

func configureIntegrityPolicy(c *cobra.Command, p *profileAPI, policy map[string]any) error {
	gpg, _ := policy["gpg"].(map[string]any)
	if gpg == nil {
		if policy["gpg"] != nil {
			return errors.New("invalid project GPG policy")
		}
		gpg = map[string]any{}
		policy["gpg"] = gpg
	}
	if c.Flags().Changed("gpg-mode") {
		gpg["mode"], _ = c.Flags().GetString("gpg-mode")
	}
	switch gpg["mode"] {
	case "strict", "head", "none":
	default:
		return errors.New("--gpg-mode must be strict, head or none")
	}
	repos, err := changeIntegrityValues(c, policy, "repos", "repo-url")
	if err != nil {
		return err
	}
	keys, err := changeIntegrityValues(c, gpg, "keys", "gpg-key")
	if err != nil {
		return err
	}
	if len(repos) == 0 {
		fmt.Fprintln(c.ErrOrStderr(), "Warning: Policy has no repository URLs and will never be used")
	}
	if len(keys) == 0 {
		fmt.Fprintln(c.ErrOrStderr(), "Warning: Policy has no GPG keys and will never validate any revision")
		return nil
	}
	var ring struct{ Items []gpgPublicKey }
	if err := p.client.Invoke(c.Context(), gpgService+"List", p.token, nil, &ring); err != nil {
		return err
	}
	missing := map[string]bool{}
	for _, key := range keys {
		missing[key] = true
	}
	for _, key := range ring.Items {
		delete(missing, integrityValue(key.KeyID, false))
	}
	if len(missing) > 0 {
		fmt.Fprintf(c.ErrOrStderr(), "Warning: Following GPG keys are not in repo-server keyring: %s\n", strings.Join(slices.Sorted(maps.Keys(missing)), ", "))
	}
	return nil
}

func printIntegrityPolicies(c *cobra.Command, policies []any) error {
	w := tabwriter.NewWriter(c.OutOrStdout(), 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "ID\tGPG-MODE\tGPG-KEYS\tREPO-URLS")
	for i, entry := range policies {
		policy, ok := entry.(map[string]any)
		if !ok {
			return errors.New("invalid project integrity policy")
		}
		gpg, _ := policy["gpg"].(map[string]any)
		mode, _ := gpg["mode"].(string)
		if mode == "" {
			mode = "<none>"
		}
		show := func(value any, repo bool) string {
			entries, _ := value.([]any)
			if len(entries) == 0 {
				return "<none>"
			}
			values := make([]string, 0, len(entries))
			for _, entry := range entries {
				values = append(values, integrityValue(entry, repo))
			}
			return strings.Join(values, ", ")
		}
		fmt.Fprintf(w, "%d\t%s\t%s\t%s\n", i, mode, show(gpg["keys"], false), show(policy["repos"], true))
	}
	return w.Flush()
}

func changeLegacyProjectKey(c *cobra.Command, args []string, p *profileAPI) error {
	project, err := loadProjectForUpdate(c, p, args[0])
	if err != nil {
		return err
	}
	spec := project["spec"].(map[string]any)
	keys, err := ruleEntries(spec, "signatureKeys")
	if err != nil {
		return err
	}
	key := args[1]
	idx := slices.IndexFunc(keys, func(v any) bool {
		obj, _ := v.(map[string]any)
		return obj["keyID"] == key
	})
	if c.Name() == "add-signature-key" {
		if _, err := gpgKeyID(key); err != nil {
			return err
		}
		if idx >= 0 {
			return errors.New("signature key is already defined in project")
		}
		spec["signatureKeys"] = append(keys, map[string]string{"keyID": key})
	} else {
		if idx < 0 {
			return errors.New("signature key is not configured for project")
		}
		spec["signatureKeys"] = slices.Delete(keys, idx, idx+1)
	}
	return p.client.Invoke(c.Context(), projectService+"Update", p.token, map[string]any{"project": project}, nil)
}
