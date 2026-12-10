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
		Short:  "Turn Terma notifications in coding agents off, on, or snooze them",
		Long: `Turn the Terma notes shown in coding agents off, on, or snooze them, for every
agent and session on this machine. A bare snooze lasts until tomorrow. Notes that
arrive while muted are dropped, not saved for later. Typing the same words in an
agent, such as "terma off", does the same. ` + notifications.MuteEnv + `=off turns them off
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
