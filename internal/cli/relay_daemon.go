package cli

import (
	"fmt"

	"github.com/spf13/cobra"
)

func (app *App) newRelayDaemonCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "daemon",
		Short: "Run the relay as a per-user service (launchd, systemd --user, Windows's Run key)",
	}
	cmd.AddCommand(&cobra.Command{
		Use:   "install",
		Short: "Install the relay service (disabled in 0.3.x)",
		Args:  cobra.NoArgs,
		RunE:  func(*cobra.Command, []string) error { return app.sunsetError() },
	}, &cobra.Command{
		Use:   "remove",
		Short: "Stop and remove the relay service",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := app.checkLegacyState(); err != nil {
				return err
			}
			removed := false
			if app.hasSetup() {
				if err := app.withStoppedRelay(app.checkLegacyState, func() (err error) {
					removed, err = app.removeRelayService(cmd.Context(), app.stateDir)
					return err
				}); err != nil {
					return err
				}
			}
			if removed {
				fmt.Fprintln(cmd.OutOrStdout(), "The relay service is removed.")
			} else {
				fmt.Fprintln(cmd.OutOrStdout(), "No relay service was installed.")
			}
			return nil
		},
	})
	return cmd
}
