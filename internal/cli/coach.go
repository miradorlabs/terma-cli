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

func (app *App) coachSummary(now time.Time, getenv func(string) string) string {
	state := notifications.State(app.stateDir, now, getenv)
	if _, on := notifications.Active(app.stateDir, now); on && notifications.CoachOffEnv(getenv) == "" {
		if d := coach.Load(app.stateDir, app.coachAccount()); d.Loaded() {
			state += fmt.Sprintf(", %s guide v%d", d.Source, d.Version)
		} else {
			state += ", no guide downloaded yet"
		}
	}
	return state + " (type `terma coach` for options)"
}

func (app *App) runCoachCommand(cmd *cobra.Command, args []string) error {
	if !app.stateReady() {
		return errTornDown
	}
	c, ok := notifications.ParseCommand("terma coach " + strings.Join(args, " "))
	if !ok {
		return fmt.Errorf("unknown coach command %q: run `terma coach` to see the options", strings.Join(args, " "))
	}
	msg, err := c.Run(app.stateDir, time.Now(), os.Getenv, notifications.InShell)
	if err != nil {
		return err
	}
	if c.Verb == "on" {
		app.syncCoachGuide(cmd.Context())
	}
	if c.Verb == "on" || c.Verb == "help" {
		msg = coach.Join(msg, coach.Missing(app.stateDir, app.coachAccount(), os.Getenv, time.Now()))
	}
	fmt.Fprintln(cmd.OutOrStdout(), msg)
	return nil
}

func (app *App) newCoachCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:    "coach [on|off|snooze]",
		Hidden: true,
		Short:  "Turn the Terma coach on or off, or snooze it",
		Args:   cobra.ArbitraryArgs,
		RunE:   app.runCoachCommand,
	}
	defaultHelp := cmd.HelpFunc()
	cmd.SetHelpFunc(func(c *cobra.Command, args []string) {
		if c != cmd {
			defaultHelp(c, args)
			return
		}
		if err := app.runCoachCommand(c, nil); err != nil {
			fmt.Fprintln(c.ErrOrStderr(), err)
		}
	})
	cmd.AddCommand(&cobra.Command{
		Use:    "guide [use <path>|reset]",
		Hidden: true,
		Short:  "Show the coach guide, override it with a local one (a coach.md file or a folder holding one), or reset to the downloaded guide",
		Args:   cobra.RangeArgs(0, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !app.stateReady() {
				return errTornDown
			}
			out := cmd.OutOrStdout()
			switch {
			case len(args) == 0:
			case len(args) == 2 && args[0] == "use":
				if _, err := coach.UseGuide(app.stateDir, args[1]); err != nil {
					return fmt.Errorf("use coach guide: %w", err)
				}
			case len(args) == 1 && args[0] == "reset":
				if err := coach.ResetGuide(app.stateDir); err != nil {
					return fmt.Errorf("reset coach guide: %w", err)
				}
			case len(args) == 1 && args[0] == "sync":
				app.syncCoachGuide(cmd.Context())
				return nil
			default:
				return fmt.Errorf("unknown guide command %q: use `guide`, `guide use <path>` or `guide reset`", strings.Join(args, " "))
			}
			d := coach.Load(app.stateDir, app.coachAccount())
			switch {
			case !d.Loaded():
				fmt.Fprintln(out, "no coach guide downloaded yet")
			case len(args) == 0:
				fmt.Fprintf(out, "%s v%d\n", d.Source, d.Version)
			default:
				fmt.Fprintf(out, "coach guide %s v%d is active.\n", d.Source, d.Version)
			}
			return nil
		},
	})
	return cmd
}
