package cli

import (
	"time"

	"github.com/spf13/cobra"
)

func (app *App) newSpoolCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:    "spool",
		Short:  "Manage the local event queue hooks write to (disabled in 0.3.x)",
		Hidden: true,
	}
	cmd.AddCommand(app.newSpoolFlushCommand(), app.newSpoolAwaitPushCommand())
	return cmd
}

func (app *App) newSpoolAwaitPushCommand() *cobra.Command {
	return &cobra.Command{
		Use:    "await-push <record>",
		Short:  "Internal: disabled in 0.3.x",
		Hidden: true,
		Args:   cobra.ExactArgs(1),
		RunE:   func(*cobra.Command, []string) error { return nil },
	}
}

func (app *App) newSpoolFlushCommand() *cobra.Command {
	var force, quiet bool
	var minInterval time.Duration
	cmd := &cobra.Command{
		Use:   "flush",
		Short: "Deliver queued events to Terma (disabled in 0.3.x)",
		RunE:  func(*cobra.Command, []string) error { return nil },
	}
	cmd.Flags().BoolVar(&force, "force", false, "ignore any open retry window and try now")
	cmd.Flags().BoolVar(&quiet, "quiet", false, "print nothing and exit 0 (used by hooks)")
	cmd.Flags().DurationVar(&minInterval, "min-interval", 0, "skip the flush if one ran within this duration")
	return cmd
}
