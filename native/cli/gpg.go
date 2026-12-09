package commands

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"
)

const gpgService = "/gpgkey.GPGKeyService/"

func NewProductGPGGroup() *cobra.Command {
	return &cobra.Command{Use: "gpg", Short: "Manage GPG keys used for signature verification", Run: func(c *cobra.Command, args []string) {
		c.HelpFunc()(c, args)
		os.Exit(1)
	}}
}

type gpgPublicKey struct{ KeyID, Fingerprint, SubType, Owner, KeyData string }

func nativeGPG() []nativeAction {
	list := &cobra.Command{Use: "list", Short: "List configured GPG public keys", Args: cobra.NoArgs}
	get := &cobra.Command{Use: "get KEYID", Short: "Get a GPG public key", Args: cobra.ExactArgs(1)}
	for _, cmd := range []*cobra.Command{list, get} {
		cmd.Flags().StringP("output", "o", "wide", "Output format (wide, json or yaml)")
	}
	add := &cobra.Command{Use: "add", Short: "Add GPG public keys from a file", Args: cobra.NoArgs}
	add.Flags().StringP("from", "f", "", "Public key file")
	remove := &cobra.Command{Use: "rm KEYID", Short: "Remove a GPG public key", Args: cobra.ExactArgs(1)}
	return []nativeAction{{list, listGPG}, {get, getGPG}, {add, addGPG}, {remove, removeGPG}}
}

func listGPG(cmd *cobra.Command, _ []string, p *profileAPI) error {
	var list struct{ Items []json.RawMessage }
	if err := p.client.Invoke(cmd.Context(), gpgService+"List", p.token, nil, &list); err != nil {
		return err
	}
	format, _ := cmd.Flags().GetString("output")
	if format != "" && format != "wide" {
		return writeNativeObject(cmd, list.Items, format)
	}
	w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "KEYID\tTYPE\tIDENTITY")
	for _, item := range list.Items {
		var key gpgPublicKey
		if err := json.Unmarshal(item, &key); err != nil {
			return err
		}
		fmt.Fprintf(w, "%s\t%s\t%s\n", key.KeyID, strings.ToUpper(key.SubType), key.Owner)
	}
	return w.Flush()
}

func getGPG(cmd *cobra.Command, args []string, p *profileAPI) error {
	var data json.RawMessage
	if err := p.client.Invoke(cmd.Context(), gpgService+"Get", p.token, map[string]string{"keyID": args[0]}, &data); err != nil {
		return err
	}
	format, _ := cmd.Flags().GetString("output")
	if format != "" && format != "wide" {
		return writeNativeObject(cmd, data, format)
	}
	var key gpgPublicKey
	if err := json.Unmarshal(data, &key); err != nil {
		return err
	}
	_, err := fmt.Fprintf(cmd.OutOrStdout(), "Key ID:          %s\nKey fingerprint: %s\nKey subtype:     %s\nKey owner:       %s\nKey data follows until EOF:\n%s\n", key.KeyID, key.Fingerprint, strings.ToUpper(key.SubType), key.Owner, key.KeyData)
	return err
}

func addGPG(cmd *cobra.Command, _ []string, p *profileAPI) error {
	path, _ := cmd.Flags().GetString("from")
	if path == "" {
		return errors.New("--from is mandatory")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var result struct {
		Created struct{ Items []json.RawMessage }
		Skipped []string
	}
	body := map[string]any{"publickey": map[string]string{"keyData": string(data)}}
	if err := p.client.Invoke(cmd.Context(), gpgService+"Create", p.token, body, &result); err != nil {
		return err
	}
	msg := fmt.Sprintf("Created %d key(s) from input file", len(result.Created.Items))
	if n := len(result.Skipped); n > 0 {
		msg += fmt.Sprintf(", and %d key(s) were skipped because they exist already", n)
	}
	_, err = fmt.Fprintln(cmd.OutOrStdout(), msg+".")
	return err
}

func removeGPG(cmd *cobra.Command, args []string, p *profileAPI) error {
	id := args[0]
	confirmed, err := confirmAction(cmd, fmt.Sprintf("Are you sure you want to remove '%s'? [y/n] ", id))
	if err != nil {
		return err
	}
	if !confirmed {
		_, err := fmt.Fprintf(cmd.OutOrStdout(), "The command to delete key with key ID '%s' was cancelled.\n", id)
		return err
	}
	if err := p.client.Invoke(cmd.Context(), gpgService+"Delete", p.token, map[string]string{"keyID": id}, nil); err != nil {
		return err
	}
	_, err = fmt.Fprintf(cmd.OutOrStdout(), "Deleted key with key ID %s\n", id)
	return err
}
