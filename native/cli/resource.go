package commands

import (
	"encoding/json"
	"errors"
	"fmt"
	"github.com/spf13/cobra"
	"sigs.k8s.io/yaml"
)

func writeNativeObject(cmd *cobra.Command, data any, format string) error {
	var b []byte
	var err error
	switch format {
	case "json":
		b, err = json.MarshalIndent(data, "", "  ")
	case "yaml":
		b, err = yaml.Marshal(data)
	default:
		return fmt.Errorf("unknown output format: %s", format)
	}
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(cmd.OutOrStdout(), string(b))
	return err
}

var errCompatibility = errors.New("this configuration requires the compatibility client")
