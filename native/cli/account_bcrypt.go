package commands

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/spf13/cobra"
	"golang.org/x/crypto/bcrypt"
	"golang.org/x/term"
)

// Password hashing is a local operation, including when the default profile is offline.
func addNativeBcrypt(root *cobra.Command) {
	account, _, _ := root.Find([]string{"account"})
	if old, _, _ := account.Find([]string{"bcrypt"}); old != account {
		account.RemoveCommand(old)
	}
	cmd := &cobra.Command{Use: "bcrypt", Short: "Generate a bcrypt password hash", Args: cobra.NoArgs, Annotations: map[string]string{"product": "true"}, RunE: func(c *cobra.Command, _ []string) error {
		password, _ := c.Flags().GetString("password")
		if password == "" {
			in := c.InOrStdin()
			if f, ok := in.(*os.File); ok && term.IsTerminal(int(f.Fd())) {
				fmt.Fprint(c.ErrOrStderr(), "Password: ")
				data, err := term.ReadPassword(int(f.Fd()))
				fmt.Fprintln(c.ErrOrStderr())
				if err != nil {
					return err
				}
				password = string(data)
			} else {
				line, err := bufio.NewReader(io.LimitReader(in, 75)).ReadString('\n')
				if err != nil && !errors.Is(err, io.EOF) {
					return err
				}
				password = strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r")
			}
		}
		if password == "" {
			return errors.New("enter a nonempty password")
		}
		hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
		if err != nil {
			return err
		}
		_, err = c.OutOrStdout().Write(hash)
		return err
	}}
	cmd.Flags().String("password", "", "Password to hash (defaults to stdin)")
	account.AddCommand(cmd)
}
