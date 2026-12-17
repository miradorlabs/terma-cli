package cli

import (
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/miradorlabs/terma-cli/internal/coach"
	"github.com/miradorlabs/terma-cli/internal/notifications"
)

func (app *App) newNotificationsCommand() *cobra.Command {
	return &cobra.Command{
		Use:    "notifications off|stop|mute|on|snooze [1h|today|1w]|status",
		Hidden: true,
		Short:  "Opt in to the experimental Terma coach in coding agents, or snooze or turn it off",
		Long: `The Terma coach in coding agents is experimental and off until you opt in. "on"
opts this machine in, for every agent and session; "off" opts it out. A snooze
pauses it while opted in; a bare snooze lasts until tomorrow. Typing the same
words in an agent, such as "terma on", does the same. ` + notifications.CoachEnv + `=off turns
it off regardless of this setting. The coach works from this machine only.`,
		Args: cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !app.stateReady() {
				return errTornDown
			}
			c, ok := notifications.ParseCommand("terma " + strings.Join(args, " "))
			if !ok {
				return fmt.Errorf("unknown notifications setting %q: use off (or stop, mute), on, snooze [1h|today|1w] or status", strings.Join(args, " "))
			}
			msg, err := c.Run(app.stateDir, time.Now(), notifications.CoachEnvOff(os.Getenv), notifications.InShell)
			if err != nil {
				return err
			}
			coach.RecordCommand(app.stateDir, "", "", c.Verb, time.Now())
			fmt.Fprintln(cmd.OutOrStdout(), msg)
			return nil
		},
	}
}

func (app *App) newOptInCommand(verb, short string) *cobra.Command {
	return &cobra.Command{
		Use:    verb,
		Hidden: true,
		Short:  short,
		Args:   cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if !app.stateReady() {
				return errTornDown
			}
			c, _ := notifications.ParseCommand("terma " + verb)
			msg, err := c.Run(app.stateDir, time.Now(), notifications.CoachEnvOff(os.Getenv), notifications.InShell)
			if err != nil {
				return err
			}
			coach.RecordCommand(app.stateDir, "", "", c.Verb, time.Now())
			fmt.Fprintln(cmd.OutOrStdout(), msg)
			return nil
		},
	}
}
