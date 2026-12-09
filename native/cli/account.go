package commands

import (
	"bufio"
	"errors"
	"fmt"
	"github.com/spf13/cobra"
	"math"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"
)

type nativeAction struct {
	command *cobra.Command
	run     func(*cobra.Command, []string, *profileAPI) error
}

func nativeAccounts() []nativeAction {
	info := &cobra.Command{Use: "get-user-info", Short: "Get user info", Aliases: []string{"whoami"}, Args: cobra.NoArgs}
	info.Flags().StringP("output", "o", "", "Output format. One of: yaml, json")
	list := &cobra.Command{Use: "list", Short: "List accounts", Args: cobra.NoArgs}
	get := &cobra.Command{Use: "get", Short: "Get account details", Args: cobra.NoArgs}
	for _, cmd := range []*cobra.Command{list, get} {
		cmd.Flags().StringP("output", "o", "wide", "Output format. One of: json|yaml|wide|name")
	}
	get.Flags().StringP("account", "a", "", "Account name. Defaults to the current account.")
	can := &cobra.Command{Use: "can-i ACTION RESOURCE SUBRESOURCE", Short: "Check an account permission", Args: cobra.ExactArgs(3)}
	create := &cobra.Command{Use: "generate-token", Short: "Generate account token", Args: cobra.NoArgs}
	create.Flags().StringP("expires-in", "e", "0s", "Duration before the token expires (s, m, h or d)")
	create.Flags().String("id", "", "Optional token ID")
	remove := &cobra.Command{Use: "delete-token ID", Short: "Delete an account token", Args: cobra.ExactArgs(1)}
	for _, cmd := range []*cobra.Command{create, remove} {
		cmd.Flags().StringP("account", "a", "", "Account name. Defaults to the current account.")
	}
	return []nativeAction{
		{create, createAccountToken}, {remove, deleteAccountToken},
		{info, func(c *cobra.Command, _ []string, p *profileAPI) error {
			id, err := p.client.UserInfo(c.Context(), p.token)
			if err != nil {
				return err
			}
			f, _ := c.Flags().GetString("output")
			if f != "" {
				return writeNativeObject(c, id, f)
			}
			w := c.OutOrStdout()
			fmt.Fprintf(w, "Logged In: %t\n", id.LoggedIn)
			if id.LoggedIn {
				_, err = fmt.Fprintf(w, "Username: %s\nIssuer: %s\nGroups: %s\n", id.Username, id.Issuer, strings.Join(id.Groups, ","))
			}
			return err
		}},
		{can, func(c *cobra.Command, a []string, p *profileAPI) error {
			permission, err := p.client.CanI(c.Context(), p.token, a[0], a[1], a[2])
			if err != nil {
				return err
			}
			_, err = fmt.Fprintln(c.OutOrStdout(), permission)
			return err
		}},
		{list, func(c *cobra.Command, _ []string, p *profileAPI) error {
			items, err := p.client.Accounts(c.Context(), p.token)
			if err != nil {
				return err
			}
			f, _ := c.Flags().GetString("output")
			switch f {
			case "name":
				for _, a := range items {
					if _, err := fmt.Fprintln(c.OutOrStdout(), a.Name); err != nil {
						return err
					}
				}
			case "", "wide":
				w := tabwriter.NewWriter(c.OutOrStdout(), 0, 0, 2, ' ', 0)
				fmt.Fprintln(w, "NAME\tENABLED\tCAPABILITIES")
				for _, a := range items {
					fmt.Fprintf(w, "%s\t%v\t%s\n", a.Name, a.Enabled, strings.Join(a.Capabilities, ", "))
				}
				return w.Flush()
			default:
				return writeNativeObject(c, items, f)
			}
			return nil
		}},
		{get, func(c *cobra.Command, _ []string, p *profileAPI) error {
			name, err := accountName(c, p)
			if err != nil {
				return err
			}
			a, err := p.client.Account(c.Context(), p.token, name)
			if err != nil {
				return err
			}
			f, _ := c.Flags().GetString("output")
			w := c.OutOrStdout()
			switch f {
			case "name":
				_, err = fmt.Fprintln(w, a.Name)
				return err
			case "wide", "":
				fmt.Fprintf(w, "%-20s%s\n%-20s%t\n%-20s%s\n\nTokens:\n", "Name:", a.Name, "Enabled:", a.Enabled, "Capabilities:", strings.Join(a.Capabilities, ", "))
				if len(a.Tokens) == 0 {
					_, err := fmt.Fprintln(w, "NONE")
					return err
				}
				tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
				fmt.Fprintln(tw, "ID\tISSUED AT\tEXPIRING AT")
				for _, t := range a.Tokens {
					exp, _ := t.ExpiresAt.Int64()
					issued, _ := t.IssuedAt.Int64()
					expires := "never"
					if exp > 0 {
						date := time.Unix(exp, 0)
						expires = date.Format(time.RFC3339)
						if date.Before(time.Now()) {
							expires += " (expired)"
						}
					}
					fmt.Fprintf(tw, "%s\t%s\t%s\n", t.ID, time.Unix(issued, 0).Format(time.RFC3339), expires)
				}
				return tw.Flush()
			default:
				return writeNativeObject(c, a, f)
			}
		}},
	}
}

func accountName(c *cobra.Command, p *profileAPI) (string, error) {
	if n, _ := c.Flags().GetString("account"); n != "" {
		return n, nil
	}
	id, err := p.client.UserInfo(c.Context(), p.token)
	if err != nil {
		return "", err
	}
	return id.Username, nil
}

func tokenSeconds(value string) (int64, error) {
	if len(value) >= 2 {
		units := map[byte]int64{'s': 1, 'm': 60, 'h': 3600, 'd': 86400}
		factor := units[value[len(value)-1]]
		n, err := strconv.ParseUint(value[:len(value)-1], 10, 63)
		if factor != 0 && err == nil && n <= uint64(math.MaxInt64/factor) {
			return int64(n) * factor, nil
		}
	}
	return 0, errors.New("invalid token duration (expected an unsigned number followed by s, m, h or d)")
}

func createAccountToken(c *cobra.Command, _ []string, p *profileAPI) error {
	value, _ := c.Flags().GetString("expires-in")
	seconds, err := tokenSeconds(value)
	if err != nil {
		return err
	}
	name, err := accountName(c, p)
	if err != nil {
		return err
	}
	id, _ := c.Flags().GetString("id")
	issued, err := p.client.CreateAccountToken(c.Context(), p.token, name, id, seconds)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(c.OutOrStdout(), issued)
	return err
}

func deleteAccountToken(c *cobra.Command, args []string, p *profileAPI) error {
	name, err := accountName(c, p)
	if err != nil {
		return err
	}
	confirmed, err := confirmAction(c, fmt.Sprintf("Are you sure you want to delete '%s' token? [y/n]", args[0]))
	if err != nil {
		return err
	}
	if !confirmed {
		_, err := fmt.Fprintf(c.OutOrStdout(), "The command to delete '%s' was cancelled.\n", args[0])
		return err
	}
	return p.client.DeleteAccountToken(c.Context(), p.token, name, args[0])
}

func confirmAction(c *cobra.Command, question string) (bool, error) {
	prompt, _ := c.Flags().GetBool("prompts-enabled")
	if !prompt {
		return true, nil
	}
	return askConfirmation(c, question)
}

func askConfirmation(c *cobra.Command, question string) (bool, error) {
	reader, ok := c.InOrStdin().(*bufio.Reader)
	if !ok {
		reader = bufio.NewReader(c.InOrStdin())
		c.SetIn(reader)
	}
	for {
		if _, err := fmt.Fprint(c.OutOrStdout(), question); err != nil {
			return false, err
		}
		answer, err := reader.ReadString('\n')
		if err != nil {
			return false, err
		}
		switch strings.ToLower(strings.TrimSpace(answer)) {
		case "y", "yes":
			return true, nil
		case "n", "no":
			return false, nil
		}
	}
}
