package cli

import (
	"github.com/spf13/cobra"
)

func (app *App) newRelayCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:    "relay",
		Short:  "The local OTLP relay that forwards only what your policy collects",
		Hidden: true,
	}
	cmd.AddCommand(app.newRelayRunCommand(), app.newRelaySetupCommand(), app.newRelayDaemonCommand(), app.newRelaySuperviseCommand(), app.newRelayClassifyCommand(), app.newRelayAuthHeaderCommand())
	return cmd
}
