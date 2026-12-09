package commands

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
)

func nativeProjectRoles() []nativeAction {
	var actions []nativeAction
	for _, use := range []string{"list PROJECT", "get PROJECT ROLE", "create PROJECT ROLE", "delete PROJECT ROLE", "add-group PROJECT ROLE GROUP", "remove-group PROJECT ROLE GROUP", "add-policy PROJECT ROLE", "remove-policy PROJECT ROLE", "create-token PROJECT ROLE", "delete-token PROJECT ROLE ISSUED-AT", "list-tokens PROJECT ROLE"} {
		name := strings.Fields(use)[0]
		c := &cobra.Command{Use: use, Short: strings.ReplaceAll(name, "-", " ") + " for a project role", Args: cobra.ExactArgs(len(strings.Fields(use)) - 1)}
		run := mutateProjectRole
		f := c.Flags()
		switch name {
		case "list":
			f.StringP("output", "o", "wide", "Output format (wide, name, json or yaml)")
			run = readProjectRole
		case "get":
			run = readProjectRole
		case "create":
			f.String("description", "", "Role description")
		case "add-policy", "remove-policy":
			f.StringP("action", "a", "", "Action to grant or deny")
			f.StringP("permission", "p", "allow", "Permission (allow or deny)")
			f.StringP("object", "o", "", "Project-scoped object")
			f.StringP("resource", "r", "applications", "Project-scoped resource")
		case "create-token":
			c.Aliases = []string{"token-create"}
			f.StringP("expires-in", "e", "", "Token lifetime")
			f.StringP("id", "i", "", "Token ID")
			f.BoolP("token-only", "t", false, "Print the issued token only")
			run = projectTokenAction
		case "delete-token":
			c.Aliases = []string{"remove-token", "token-delete"}
			run = projectTokenAction
		case "list-tokens":
			c.Aliases = []string{"list-token", "token-list"}
			f.BoolP("unixtime", "u", false, "Show Unix timestamps")
			run = readProjectRole
		}
		actions = append(actions, nativeAction{c, run})
	}
	return actions
}

type roleToken struct {
	ID      string `json:"id"`
	Issued  int64  `json:"iat"`
	Expires int64  `json:"exp"`
}
type nativeRole struct {
	Name, Description string
	Policies, Groups  []string
	JWTTokens         []roleToken
}

func projectTokenTime(t int64) string {
	if t <= 0 {
		return "Never"
	}
	return time.Unix(t, 0).Format(time.RFC3339)
}
func readProjectRole(c *cobra.Command, args []string, p *profileAPI) error {
	var obj struct {
		Spec   struct{ Roles []json.RawMessage }
		Status struct {
			JWTTokensByRole map[string]struct{ Items []roleToken }
		}
	}
	if err := p.client.Invoke(c.Context(), projectService+"Get", p.token, map[string]string{"name": args[0]}, &obj); err != nil {
		return err
	}
	format, _ := c.Flags().GetString("output")
	if c.Name() == "list" && (format == "json" || format == "yaml") {
		if obj.Spec.Roles == nil {
			obj.Spec.Roles = []json.RawMessage{}
		}
		return writeNativeObject(c, obj.Spec.Roles, format)
	}
	w := tabwriter.NewWriter(c.OutOrStdout(), 0, 0, 2, ' ', 0)
	list := c.Name() == "list"
	if list {
		switch format {
		case "", "wide":
			fmt.Fprintln(w, "ROLE-NAME\tDESCRIPTION")
		case "name":
		default:
			return fmt.Errorf("unknown output format: %s", format)
		}
	}
	var selected *nativeRole
	var policies []string
	for _, raw := range obj.Spec.Roles {
		var role nativeRole
		if err := json.Unmarshal(raw, &role); err != nil {
			return err
		}
		if list {
			if format == "name" {
				fmt.Fprintln(w, role.Name)
			} else {
				fmt.Fprintf(w, "%s\t%s\n", role.Name, role.Description)
			}
			continue
		}
		if args[1] == role.Name {
			selected = &role
		}
		policies = append(policies, fmt.Sprintf("p, proj:%s:%s, projects, get, %s, allow", args[0], role.Name, args[0]))
		policies = append(policies, role.Policies...)
		for _, g := range role.Groups {
			policies = append(policies, fmt.Sprintf("g, %s, proj:%s:%s", g, args[0], role.Name))
		}
	}
	if list {
		return w.Flush()
	}
	if selected == nil {
		return fmt.Errorf("role %q does not exist in project %q", args[1], args[0])
	}
	tokens := obj.Status.JWTTokensByRole[selected.Name].Items
	if tokens == nil {
		tokens = selected.JWTTokens
	}
	if c.Name() == "get" {
		fmt.Fprintf(w, "%-15s%s\n%-15s%s\nPolicies:\n%s\nGroups:\n", "Role Name:", selected.Name, "Description:", selected.Description, strings.Join(policies, "\n"))
		if len(selected.Groups) == 0 {
			fmt.Fprintln(w, "<none>")
		} else {
			for _, g := range selected.Groups {
				fmt.Fprintln(w, "  - "+g)
			}
		}
		fmt.Fprintln(w, "JWT Tokens:\nID\tISSUED-AT\tEXPIRES-AT")
		for _, t := range tokens {
			expires := "<none>"
			if t.Expires > 0 {
				expires = projectTokenTime(t.Expires)
			}
			fmt.Fprintf(w, "%d\t%s\t%s\n", t.Issued, projectTokenTime(t.Issued), expires)
		}
	} else if len(tokens) == 0 {
		fmt.Fprintf(w, "No tokens for %s.%s\n", args[0], args[1])
	} else {
		fmt.Fprintln(w, "ID\tISSUED AT\tEXPIRES AT")
		unix, _ := c.Flags().GetBool("unixtime")
		for _, t := range tokens {
			if unix {
				fmt.Fprintf(w, "%s\t%d\t%d\n", t.ID, t.Issued, t.Expires)
			} else {
				fmt.Fprintf(w, "%s\t%s\t%s\n", t.ID, projectTokenTime(t.Issued), projectTokenTime(t.Expires))
			}
		}
	}
	return w.Flush()
}

func mutateProjectRole(c *cobra.Command, args []string, p *profileAPI) error {
	obj, err := loadProjectForUpdate(c, p, args[0])
	if err != nil {
		return err
	}
	spec := obj["spec"].(map[string]any)
	roles, err := ruleEntries(spec, "roles")
	if err != nil {
		return err
	}
	var role map[string]any
	index := -1
	for i, item := range roles {
		r, ok := item.(map[string]any)
		if !ok {
			return errors.New("invalid project role")
		}
		if r["name"] == args[1] {
			index, role = i, r
			break
		}
	}
	name := args[1]
	message, prompt := "", ""
	switch c.Name() {
	case "create":
		if role != nil {
			fmt.Fprintf(c.OutOrStdout(), "Role '%s' already exists\n", name)
			return nil
		}
		description, _ := c.Flags().GetString("description")
		spec["roles"] = append(roles, map[string]any{"name": name, "description": description})
		message = fmt.Sprintf("Role '%s' created", name)
	case "delete":
		if role == nil {
			fmt.Fprintf(c.OutOrStdout(), "Role '%s' does not exist in project\n", name)
			return nil
		}
		spec["roles"] = slices.Delete(roles, index, index+1)
		prompt = fmt.Sprintf("delete role '%s'", name)
		message = fmt.Sprintf("Role '%s' deleted", name)
	default:
		if role == nil {
			return fmt.Errorf("role %q does not exist in project %q", name, args[0])
		}
		field, value := "groups", ""
		if strings.HasSuffix(c.Name(), "-policy") {
			field = "policies"
			get := func(key string) string { v, _ := c.Flags().GetString(key); return v }
			resource, permission := get("resource"), get("permission")
			if !slices.Contains([]string{"applications", "applicationsets", "logs", "exec", "clusters", "repositories"}, resource) {
				return errors.New("resource must be project scoped")
			}
			if permission != "allow" && permission != "deny" {
				return errors.New("permission must be allow or deny")
			}
			value = fmt.Sprintf("p, proj:%s:%s, %s, %s, %s/%s, %s", args[0], name, resource, get("action"), args[0], get("object"), permission)
		} else {
			value = args[2]
		}
		entries, err := ruleEntries(role, field)
		if err != nil {
			return err
		}
		i := slices.IndexFunc(entries, func(v any) bool { return v == value })
		if strings.HasPrefix(c.Name(), "add-") {
			if field == "groups" {
				if i >= 0 {
					fmt.Fprintf(c.OutOrStdout(), "Group '%s' already present in role '%s'\n", value, name)
					return nil
				}
				message = fmt.Sprintf("Group '%s' added to role '%s'", value, name)
			}
			role[field] = append(entries, value)
		} else {
			if i < 0 {
				if field == "groups" {
					fmt.Fprintf(c.OutOrStdout(), "Group '%s' not present in role '%s'\n", value, name)
				}
				return nil
			}
			role[field] = slices.Delete(entries, i, i+1)
			if field == "groups" {
				prompt = fmt.Sprintf("remove group '%s' from role '%s'", value, name)
				message = fmt.Sprintf("Group '%s' removed from role '%s'", value, name)
			} else {
				prompt = fmt.Sprintf("delete policy '%s'", value)
			}
		}
	}
	if prompt != "" {
		yes, err := confirmAction(c, "Are you sure you want to "+prompt+"? [y/n] ")
		if err != nil {
			return err
		}
		if !yes {
			fmt.Fprintln(c.OutOrStdout(), "The command to "+prompt+" was cancelled.")
			return nil
		}
	}
	if err := p.client.Invoke(c.Context(), projectService+"Update", p.token, map[string]any{"project": obj}, nil); err != nil {
		return err
	}
	if message != "" {
		fmt.Fprintln(c.OutOrStdout(), message)
	}
	return nil
}
func projectTokenAction(c *cobra.Command, args []string, p *profileAPI) error {
	req := map[string]any{"project": args[0], "role": args[1]}
	if c.Name() == "delete-token" {
		iat, err := strconv.ParseInt(args[2], 10, 64)
		if err != nil {
			return err
		}
		yes, err := confirmAction(c, fmt.Sprintf("Are you sure you want to delete project token '%d'? [y/n] ", iat))
		if err != nil {
			return err
		}
		if !yes {
			fmt.Fprintf(c.OutOrStdout(), "The command to delete project token '%d' was cancelled.\n", iat)
			return nil
		}
		req["iat"] = iat
		return p.client.Invoke(c.Context(), projectService+"DeleteToken", p.token, req, nil)
	}
	life, _ := c.Flags().GetString("expires-in")
	if life == "" {
		life = "0s"
	}
	seconds, err := tokenSeconds(life)
	if err != nil {
		return err
	}
	req["expiresIn"] = seconds
	req["id"], _ = c.Flags().GetString("id")
	var issued struct{ Token string }
	if err := p.client.Invoke(c.Context(), projectService+"CreateToken", p.token, req, &issued); err != nil {
		return err
	}
	var claims struct {
		Sub, Jti string
		Iat, Exp int64
	}
	if !readTokenClaims(issued.Token, &claims) {
		return errors.New("server returned a malformed project token")
	}
	if only, _ := c.Flags().GetBool("token-only"); only {
		_, err = fmt.Fprintln(c.OutOrStdout(), issued.Token)
	} else {
		_, err = fmt.Fprintf(c.OutOrStdout(), "Create token succeeded for %s.\n  ID: %s\n  Issued At: %s\n  Expires At: %s\n  Token: %s\n", claims.Sub, claims.Jti, projectTokenTime(claims.Iat), projectTokenTime(claims.Exp), issued.Token)
	}
	return err
}
