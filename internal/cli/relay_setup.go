package cli

import (
	"github.com/spf13/cobra"

	"github.com/miradorlabs/terma-cli/internal/relay/claim"
)

func (app *App) newRelaySetupCommand() *cobra.Command {
	var addr, selected string
	var noStart bool
	cmd := &cobra.Command{
		Use:   "setup",
		Short: "Point the agents' global exporters at the local relay (disabled in 0.3.x)",
		Args:  cobra.NoArgs,
		RunE:  func(*cobra.Command, []string) error { return app.sunsetError() },
	}
	cmd.Flags().StringVar(&addr, "addr", "", "the loopback address the relay listens on (default "+claim.DefaultAddr+")")
	cmd.Flags().StringVar(&selected, "harness", "", "the agents to point at the relay")
	cmd.Flags().BoolVar(&noStart, "no-start", false, "do not start the relay now")
	return cmd
}
