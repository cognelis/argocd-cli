package commands

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/spf13/cobra"
)

func nativeProjectRules() []nativeAction {
	var actions []nativeAction
	for _, name := range []string{"add-signature-key", "remove-signature-key"} {
		c := &cobra.Command{Use: name + " PROJECT KEY-ID", Args: cobra.ExactArgs(2), Deprecated: "Configure Git policies with proj source-integrity instead."}
		actions = append(actions, nativeAction{c, changeLegacyProjectKey})
	}
	for _, scope := range []string{"namespace", "cluster"} {
		for _, operation := range []string{"allow", "deny"} {
			name := operation + "-" + scope + "-resource"
			cmd := &cobra.Command{Use: name + " PROJECT GROUP KIND", Short: "Update project resource permissions", Args: cobra.ExactArgs(3)}
			def := "deny"
			if scope == "cluster" {
				cmd.Use += " [NAME]"
				cmd.Args = cobra.RangeArgs(3, 4)
				def = "allow"
			}
			cmd.Flags().StringP("list", "l", def, "Choose the allow list or deny list")
			actions = append(actions, nativeAction{cmd, updateProjectRule})
		}
	}
	for _, operation := range []string{"add", "remove"} {
		for _, use := range []string{"destination PROJECT SERVER/NAME NAMESPACE", "destination-service-account PROJECT SERVER NAMESPACE SERVICE_ACCOUNT", "orphaned-ignore PROJECT GROUP KIND"} {
			cmd := &cobra.Command{Use: operation + "-" + use, Short: "Update project destinations and orphan monitoring", Args: cobra.ExactArgs(len(strings.Fields(use)) - 1)}
			switch cmd.Name() {
			case "add-destination":
				cmd.Flags().Bool("name", false, "Identify the cluster by name")
			case "add-destination-service-account":
				cmd.Flags().String("service-account-namespace", "", "Namespace of the service account")
			case "add-orphaned-ignore", "remove-orphaned-ignore":
				cmd.Flags().String("name", "", "Resource name pattern")
			}
			actions = append(actions, nativeAction{cmd, updateProjectRule})
		}
		for _, use := range []string{"source PROJECT URL", "source-namespace PROJECT NAMESPACE"} {
			cmd := &cobra.Command{Use: operation + "-" + use, Short: "Update the project's allowed sources", Args: cobra.ExactArgs(2)}
			actions = append(actions, nativeAction{cmd, updateProjectRule})
		}
	}
	return actions
}

func updateProjectRule(c *cobra.Command, args []string, p *profileAPI) error {
	obj, err := loadProjectForUpdate(c, p, args[0])
	if err != nil {
		return err
	}
	spec := obj["spec"].(map[string]any)
	var changed bool
	var message string
	if strings.HasSuffix(c.Name(), "-resource") {
		message, err = changeResourceRule(c, args, spec)
		changed = message != ""
	} else if strings.Contains(c.Name(), "destination") || strings.HasSuffix(c.Name(), "-orphaned-ignore") {
		err = changeDestinationRule(c, args, spec)
		changed = err == nil
	} else {
		changed, err = changeSourceRule(c, args[1], spec)
	}
	if err != nil || !changed {
		return err
	}
	if err := p.client.Invoke(c.Context(), projectService+"Update", p.token, map[string]any{"project": obj}, nil); err != nil {
		return err
	}
	if message != "" {
		c.Println(message)
	}
	return nil
}

func ruleEntries(spec map[string]any, key string) ([]any, error) {
	if spec[key] == nil {
		return nil, nil
	}
	if entries, ok := spec[key].([]any); ok {
		return entries, nil
	}
	return nil, errors.New("invalid project rule list")
}

func changeResourceRule(c *cobra.Command, args []string, spec map[string]any) (string, error) {
	list, _ := c.Flags().GetString("list")
	allow := list == "allow" || list == "white"
	scope, label := "namespace", "namespaced"
	if strings.Contains(c.Name(), "-cluster-") {
		scope, label = "cluster", "cluster"
	}
	suffix, action := "Blacklist", "denied"
	if allow {
		suffix, action = "Whitelist", "allowed"
	}
	key := scope + "Resource" + suffix
	rules, err := ruleEntries(spec, key)
	if err != nil {
		return "", err
	}
	group, kind := args[1], args[2]
	name := ""
	obj := map[string]any{"group": group, "kind": kind}
	target := fmt.Sprintf("Group '%s' and kind '%s'", group, kind)
	if scope == "cluster" {
		if len(args) == 4 {
			name = args[3]
			obj["name"] = name
		}
		target = fmt.Sprintf("Group '%s', kind '%s', and name '%s'", group, kind, name)
	}
	index := -1
	for i, raw := range rules {
		item, ok := raw.(map[string]any)
		if !ok {
			return "", errors.New("invalid project resource rule")
		}
		g, _ := item["group"].(string)
		k, _ := item["kind"].(string)
		n, _ := item["name"].(string)
		if g == group && k == kind && (scope == "namespace" || n == name) {
			index = i
			break
		}
	}
	add := strings.HasPrefix(c.Name(), "allow-") == allow
	if add == (index >= 0) {
		return "", nil
	}
	verb := "added to"
	if add {
		spec[key] = append(rules, obj)
	} else {
		spec[key] = slices.Delete(rules, index, index+1)
		verb = "removed from"
	}
	return fmt.Sprintf("%s is %s %s %s resources", target, verb, action, label), nil
}

var projectSSHURL = regexp.MustCompile("^(ssh://)?([^/:]*?)@[^@]+$")

func comparableRepoURL(repo string) string {
	value := strings.ToLower(strings.TrimSpace(repo))
	if projectSSHURL.MatchString(value) && !strings.HasPrefix(value, "ssh://") {
		value = "ssh://" + strings.Replace(value, ":", "/", 1)
	}
	u, err := url.Parse(strings.TrimSuffix(value, ".git"))
	if err != nil {
		return repo
	}
	if normalized := strings.TrimPrefix(u.String(), "ssh://"); normalized != "" {
		return normalized
	}
	return repo
}

func changeSourceRule(c *cobra.Command, value string, spec map[string]any) (bool, error) {
	namespace := strings.HasSuffix(c.Name(), "-namespace")
	add := strings.HasPrefix(c.Name(), "add-")
	key, topic := "sourceRepos", "repository"
	if namespace {
		key, topic = "sourceNamespaces", "namespace"
	}
	items, err := ruleEntries(spec, key)
	if err != nil {
		return false, err
	}
	for i, raw := range items {
		item, ok := raw.(string)
		if !ok {
			return false, errors.New("invalid project source rule")
		}
		if add {
			match := item == value
			if !namespace {
				normalized := comparableRepoURL(item)
				match = normalized != "" && normalized == comparableRepoURL(value)
			}
			if item == "*" || match {
				if namespace {
					item = "*"
				}
				fmt.Fprintf(c.OutOrStdout(), "Source %s '%s' already allowed in project\n", topic, item)
				return false, nil
			}
		} else if item == value && !(namespace && item == "*") {
			spec[key] = slices.Delete(items, i, i+1)
			return true, nil
		}
	}
	if add {
		spec[key] = append(items, value)
		return true, nil
	}
	if namespace {
		fmt.Fprintf(c.OutOrStdout(), "Source namespace '%s' does not exist in project or cannot be removed\n", value)
	} else {
		fmt.Fprintf(c.OutOrStdout(), "Source repository '%s' does not exist in project\n", value)
	}
	return false, nil
}

func changeDestinationRule(c *cobra.Command, args []string, spec map[string]any) error {
	add := strings.HasPrefix(c.Name(), "add-")
	key := "destinations"
	target := map[string]any{"namespace": args[2], "server": args[1]}
	switch {
	case strings.HasSuffix(c.Name(), "orphaned-ignore"):
		if spec["orphanedResources"] == nil {
			spec["orphanedResources"] = map[string]any{}
		}
		nested, ok := spec["orphanedResources"].(map[string]any)
		if !ok {
			return errors.New("invalid project orphanedResources")
		}
		spec = nested
		name, _ := c.Flags().GetString("name")
		key = "ignore"
		target = map[string]any{"group": args[1], "kind": args[2], "name": name}
	case strings.HasSuffix(c.Name(), "service-account"):
		key = "destinationServiceAccounts"
		account := args[3]
		if add {
			ns, _ := c.Flags().GetString("service-account-namespace")
			if strings.Contains(ns, "*") || strings.Contains(account, "*") {
				return errors.New("a destination service account cannot contain wildcards")
			}
			if ns != "" {
				account = ns + ":" + account
			}
		}
		target["defaultServiceAccount"] = account
	default:
		if named, _ := c.Flags().GetBool("name"); named {
			delete(target, "server")
			target["name"] = args[1]
		}
	}
	items, err := ruleEntries(spec, key)
	if err != nil {
		return err
	}
	matches := func(raw any) bool {
		item, ok := raw.(map[string]any)
		if !ok {
			return false
		}
		for k, v := range target {
			value, _ := item[k].(string)
			if value != v {
				return false
			}
		}
		return true
	}
	i := slices.IndexFunc(items, matches)
	if add {
		if i >= 0 {
			return fmt.Errorf("specified entry is already defined in project %s", key)
		}
		spec[key] = append(items, target)
	} else {
		if i < 0 {
			return fmt.Errorf("specified entry does not exist in project %s", key)
		}
		if key == "destinationServiceAccounts" {
			spec[key] = slices.DeleteFunc(items, matches)
		} else {
			spec[key] = slices.Delete(items, i, i+1)
		}
	}
	return nil
}
