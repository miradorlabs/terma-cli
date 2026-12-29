package cli

import (
	"os"

	"github.com/spf13/cobra"

	"github.com/miradorlabs/terma-cli/internal/hooks/dispatch"
)

// HooksDisabled reports whether hooks are disabled; in the 0.3.x sunset release they are
// always off so no harness or git hook captures, spools, stamps, or spawns telemetry work.
func HooksDisabled() bool { return true }

func (app *App) newHookCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:    "hook <event> [args...]",
		Short:  "Internal: the runtime behind every installed hook shim",
		Hidden: true,
		Args:   cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cwd, _ := os.Getwd()
			status := dispatch.Run(cmd.Context(), app.hookDeps(), dispatch.Request{
				Event: args[0], Args: args[1:],
				Stdin: cmd.InOrStdin(), Stdout: cmd.OutOrStdout(), Stderr: cmd.ErrOrStderr(),
				Version: app.version, Debug: os.Getenv("TERMA_DEBUG") != "", HooksOff: HooksDisabled(), Cwd: cwd,
			})
			if status != 0 {
				return exitWith(status)
			}
			return nil
		},
	}
	cmd.Flags().Bool("user", false, "internal: a machine-wide hook entry")
	cmd.Flags().SetInterspersed(false)
	return cmd
}

// hookDeps passes no spool, claim, flush, or push callbacks so render and hooks-off
// passthroughs keep working for wrapped user commands without emitting any telemetry.
func (app *App) hookDeps() dispatch.Deps {
	return dispatch.Deps{
		ConfigDir: app.dir,
		StateDir:  app.stateDir,
		Agents:    app.agents,
		Profile:   func() dispatch.Profile { return dispatch.Profile{} },
	}
}
