package cli

import (
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/miradorlabs/terma-cli/internal/notifications"
)

func (app *App) newNotificationsCommand() *cobra.Command {
	return &cobra.Command{
		Use:    "notifications off|stop|mute|on|snooze [1h|today|1w]|status",
		Hidden: true,
		Short:  "Opt in to experimental Terma notifications in coding agents, or snooze or turn them off",
		Long: `Terma notes in coding agents are experimental and off until you opt in. "on" opts
this machine in, for every agent and session; "off" opts it out. A snooze pauses
them while opted in; a bare snooze lasts until tomorrow. Notes that arrive while
snoozed or off are dropped, not saved for later. Typing the same words in an
agent, such as "terma on", does the same. ` + notifications.MuteEnv + `=off turns them off
regardless of this setting.`,
		Args: cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !app.stateReady() {
				return errTornDown
			}
			c, ok := notifications.ParseCommand("terma " + strings.Join(args, " "))
			if !ok {
				return fmt.Errorf("unknown notifications setting %q: use off (or stop, mute), on, snooze [1h|today|1w] or status", strings.Join(args, " "))
			}
			msg, err := c.Run(app.stateDir, time.Now(), notifications.EnvMuted(os.Getenv), notifications.InShell)
			if err != nil {
				return err
			}
			fmt.Fprintln(cmd.OutOrStdout(), msg)
			return nil
		},
	}
}
