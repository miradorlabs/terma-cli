package cli

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/miradorlabs/terma-cli/internal/ui/output"
)

func (app *App) textOnly(cmd *cobra.Command) error {
	if app.flags.output == "" {
		return nil
	}
	format, err := app.resolveFormat()
	if err != nil {
		return err
	}
	if format != output.FormatTable {
		return fmt.Errorf("`%s` supports table output, not %s", cmd.CommandPath(), format)
	}
	return nil
}

func refuseUnknownSubcommands(parent *cobra.Command) {
	for _, cmd := range parent.Commands() {
		if cmd.HasSubCommands() && !cmd.Runnable() {
			cmd.RunE = func(cmd *cobra.Command, args []string) error {
				if len(args) > 0 {
					return fmt.Errorf("unknown command %q for %q; `%s --help` lists them", args[0], cmd.CommandPath(), cmd.CommandPath())
				}
				return cmd.Help()
			}
		}
		refuseUnknownSubcommands(cmd)
	}
}
