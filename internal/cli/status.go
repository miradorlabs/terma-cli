package cli

import "github.com/spf13/cobra"

func (app *App) newStatusCommand() *cobra.Command {
	return &cobra.Command{
		Use:    "status",
		Hidden: true,
		Short:  "Show setup readiness (0.3.x is deprecated; upgrade to the latest terma CLI)",
		RunE: func(cmd *cobra.Command, _ []string) error {
			app.renderSunsetDoctor(cmd.OutOrStdout())
			return exitWith(1)
		},
	}
}
