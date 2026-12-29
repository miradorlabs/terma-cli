package cli

import "github.com/spf13/cobra"

func (app *App) newSwitchCommand() *cobra.Command {
	var noBrowser, assumeYes bool
	cmd := &cobra.Command{
		Use:   "switch",
		Short: "Disabled in 0.3.x; upgrade to the latest terma CLI for personal orgs",
		Args:  cobra.NoArgs,
		RunE:  func(*cobra.Command, []string) error { return app.sunsetError() },
	}
	cmd.Flags().BoolVar(&noBrowser, "no-browser", false, "print the sign-in URL instead of opening a browser")
	cmd.Flags().BoolVarP(&assumeYes, "yes", "y", false, "skip switch's confirmation")
	return cmd
}
