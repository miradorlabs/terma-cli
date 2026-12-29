package cli

import "github.com/spf13/cobra"

func (app *App) newRelaySuperviseCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "supervise",
		Short: "Keep the relay running while its service is installed (disabled in 0.3.x)",
		Args:  cobra.NoArgs,
		RunE:  func(*cobra.Command, []string) error { return nil },
	}
}
