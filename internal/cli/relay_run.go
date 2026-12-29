package cli

import (
	"time"

	"github.com/spf13/cobra"

	"github.com/miradorlabs/terma-cli/internal/relay/daemon"
)

func (app *App) newRelayRunCommand() *cobra.Command {
	var idle time.Duration
	var addr string
	var quiet, asService, follow bool
	var launch daemon.Launch
	cmd := &cobra.Command{
		Use:   "run",
		Short: "Run the relay (disabled in 0.3.x)",
		Args:  cobra.NoArgs,
		// Exit 0 immediately so launchd (SuccessfulExit=false) and systemd (Restart=on-failure)
		// stop starting the 0.3.x relay without crash-looping.
		RunE: func(*cobra.Command, []string) error { return nil },
	}
	cmd.Flags().DurationVar(&idle, "idle", 8*time.Hour, "exit after this long with no export and nothing held or queued (0: never)")
	cmd.Flags().StringVar(&addr, "addr", "", "listen here instead of the address `terma setup` recorded")
	cmd.Flags().BoolVar(&quiet, "quiet", false, "print nothing")
	cmd.Flags().BoolVar(&asService, "service", false, "run as the relay service")
	cmd.Flags().Var(&launch, "launch", "what started this relay: hook or manual")
	_ = cmd.Flags().MarkHidden("launch")
	cmd.Flags().BoolVar(&follow, "follow", false, "wait for the running relay to stop, then run in its place")
	_ = cmd.Flags().MarkHidden("follow")
	_ = cmd.Flags().MarkHidden("service")
	return cmd
}
