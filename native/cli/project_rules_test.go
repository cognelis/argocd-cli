package commands

import (
	"testing"

	"github.com/spf13/cobra"
)

func TestNativeDestinationRules(t *testing.T) {
	commands := map[string]*cobra.Command{}
	for _, a := range nativeProjectRules() {
		commands[a.command.Name()] = a.command
	}
	for _, test := range []struct {
		name       string
		args       []string
		opt, value string
	}{
		{"destination", []string{"demo", "cluster", "ns"}, "", ""},
		{"destination-service-account", []string{"demo", "cluster", "ns", "reader"}, "service-account-namespace", "ops"},
		{"orphaned-ignore", []string{"demo", "", "Pod"}, "name", "generated-*"},
	} {
		t.Run(test.name, func(t *testing.T) {
			spec := map[string]any{}
			add, del := commands["add-"+test.name], commands["remove-"+test.name]
			if test.opt != "" {
				if err := add.Flags().Set(test.opt, test.value); err != nil {
					t.Fatal(err)
				}
			}
			if err := changeDestinationRule(add, test.args, spec); err != nil {
				t.Fatal(err)
			}
			if err := changeDestinationRule(add, test.args, spec); err == nil {
				t.Fatal("duplicate accepted")
			}
			args := append([]string(nil), test.args...)
			switch test.name {
			case "orphaned-ignore":
				del.Flags().Set("name", test.value)
			case "destination-service-account":
				args[3] = "ops:reader"
			}
			if err := changeDestinationRule(del, args, spec); err != nil {
				t.Fatal(err)
			}
			if err := changeDestinationRule(del, args, spec); err == nil {
				t.Fatal("missing entry accepted")
			}
		})
	}
}
