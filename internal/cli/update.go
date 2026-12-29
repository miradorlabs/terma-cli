package cli

import "github.com/spf13/cobra"

func (app *App) newUpdateCommand() *cobra.Command {
	var check, force, refresh bool
	var automatic string
	cmd := &cobra.Command{
		Use:   "update",
		Short: "0.3.x is deprecated; upgrade to the latest terma CLI for personal orgs",
		Long: `terma 0.3.x (team orgs) has been sunset and no further 0.3.x updates will be
published. Upgrade to the latest terma CLI for personal orgs and run ` + "`terma setup`" + `.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if refresh {
				return app.runRefresh(cmd.Context(), cmd.OutOrStdout())
			}
			return app.sunsetError()
		},
	}
	cmd.Flags().BoolVar(&check, "check", false, "check for a newer published release without installing")
	cmd.Flags().BoolVar(&force, "force", false, "replace a source/development build with the latest published release of its line")
	cmd.Flags().StringVar(&automatic, "auto", "", "automatic updates: on, off, or status")
	cmd.Flags().BoolVar(&refresh, "refresh", false, "stop the 0.3.x relay and clear local telemetry state")
	_ = cmd.Flags().MarkHidden("refresh")
	return cmd
}
