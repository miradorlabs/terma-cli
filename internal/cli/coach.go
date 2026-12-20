package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/coach"
	"github.com/miradorlabs/terma-cli/internal/notifications"
)

const (
	staleCoachSkill = "terma-coach"
	noCoachGuide    = "no guide (not downloaded yet)"
)

func staleCoachSkillDirs(discovered []agents.AgentTools, home string) []string {
	seen := map[string]bool{}
	var out []string
	for _, at := range discovered {
		for _, s := range at.Skills {
			if !s.Managed || !strings.EqualFold(s.Name, staleCoachSkill) {
				continue
			}
			path := s.Path
			if rest, ok := strings.CutPrefix(path, "~/"); ok && home != "" {
				path = filepath.Join(home, rest)
			}
			if !filepath.IsAbs(path) || seen[path] {
				continue
			}
			if _, ok := agents.ReadManagedSkillMetadata(path, staleCoachSkill); ok {
				seen[path] = true
				out = append(out, path)
			}
		}
	}
	return out
}

func (app *App) removeStaleCoachSkills(say func(string)) error {
	home, _ := os.UserHomeDir()
	var errs []error
	for _, dir := range staleCoachSkillDirs(app.agents.DiscoverTools(), home) {
		if err := os.RemoveAll(dir); err != nil {
			errs = append(errs, err)
			continue
		}
		say("Removed the old Terma coach skill at " + dir + ".")
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("remove old coach skills: %w", err)
	}
	return nil
}

func (app *App) coachSummary(now time.Time, getenv func(string) string) string {
	state := notifications.State(app.stateDir, now, getenv)
	if _, on := notifications.Active(app.stateDir, now); on && notifications.CoachOffEnv(getenv) == "" {
		guide := noCoachGuide
		if d := coach.Load(app.stateDir, app.coachAccount()); d.Loaded() {
			guide = fmt.Sprintf("guide v%d", d.Version)
		}
		state += ", " + guide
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
	fmt.Fprintln(cmd.OutOrStdout(), msg)
	return nil
}

func (app *App) newCoachCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:    "coach [on|off|snooze|nudges <level>]",
		Hidden: true,
		Short:  "Turn the Terma coach on or off, snooze it, or set how often it nudges",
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
		Short:  "Show the coach guide, override it with a local one (a coach.md file or a folder holding one), or reset to the server guide",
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
			default:
				return fmt.Errorf("unknown guide command %q: use `guide`, `guide use <path>` or `guide reset`", strings.Join(args, " "))
			}
			d := coach.Load(app.stateDir, app.coachAccount())
			switch {
			case !d.Loaded() && len(args) == 1:
				fmt.Fprintf(out, "coach guide reset; %s.\n", noCoachGuide)
			case !d.Loaded():
				fmt.Fprintln(out, noCoachGuide)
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
