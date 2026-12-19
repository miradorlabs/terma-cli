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
	"github.com/miradorlabs/terma-cli/internal/ui/style"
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
	at, on := notifications.Active(app.stateDir, now)
	switch off := notifications.CoachOffEnv(getenv); {
	case off != "":
		return "off (" + off + "=off is set)"
	case at.IsZero():
		return "off (type `terma on` in an agent, or run `terma notifications on`)"
	case !on:
		return "paused (type `terma on` to resume)"
	}
	guide := noCoachGuide
	if d := coach.Load(app.stateDir, app.coachAccount()); d.Loaded() {
		guide = fmt.Sprintf("guide v%d", d.Version)
	}
	return fmt.Sprintf("on, %s, nudges: %s (type `terma off` to turn it off)", guide, notifications.NudgesLabel(notifications.Nudges(app.stateDir, getenv)))
}

func (app *App) newCoachCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:    "coach",
		Hidden: true,
		Short:  "Show, switch or reset the Terma coach pack and nudge frequency",
	}
	cmd.AddCommand(&cobra.Command{
		Use:   "nudges [guide|balanced|quiet]",
		Short: "Show or set the coach nudge frequency (guide, balanced, quiet)",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !app.stateReady() {
				return errTornDown
			}
			out := cmd.OutOrStdout()
			brand := style.For(out).Brand(":: Terma")
			if len(args) == 0 {
				label := notifications.NudgesLabel(notifications.Nudges(app.stateDir, os.Getenv))
				if _, ok := notifications.NudgesOverride(os.Getenv); ok {
					fmt.Fprintf(out, "%s coach nudges: %s (overridden by %s)\n", brand, label, notifications.NudgesEnv)
				} else {
					fmt.Fprintf(out, "%s coach nudges: %s\n", brand, label)
				}
				return nil
			}
			if err := notifications.SetNudges(app.stateDir, args[0]); err != nil {
				return err
			}
			fmt.Fprintf(out, "%s coach nudges set to %s.\n", brand, notifications.NudgesLabel(notifications.Nudges(app.stateDir, nil)))
			return nil
		},
	})
	cmd.AddCommand(&cobra.Command{
		Use:   "pack [use <path>|reset]",
		Short: "Show, switch or reset the coach pack (a coach.md file or a folder holding one)",
		Args:  cobra.RangeArgs(0, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !app.stateReady() {
				return errTornDown
			}
			out := cmd.OutOrStdout()
			switch {
			case len(args) == 0:
			case len(args) == 2 && args[0] == "use":
				if _, err := coach.UsePack(app.stateDir, args[1]); err != nil {
					return fmt.Errorf("use coach pack: %w", err)
				}
			case len(args) == 1 && args[0] == "reset":
				if err := coach.ResetPack(app.stateDir); err != nil {
					return fmt.Errorf("reset coach pack: %w", err)
				}
			default:
				return fmt.Errorf("unknown pack command %q: use `pack`, `pack use <path>` or `pack reset`", strings.Join(args, " "))
			}
			d := coach.Load(app.stateDir, app.coachAccount())
			switch {
			case !d.Loaded() && len(args) == 1:
				fmt.Fprintf(out, "coach pack reset; %s.\n", noCoachGuide)
			case !d.Loaded():
				fmt.Fprintln(out, noCoachGuide)
			case len(args) == 0:
				fmt.Fprintf(out, "%s v%d\n", d.Source, d.Version)
			default:
				fmt.Fprintf(out, "coach pack %s v%d is active.\n", d.Source, d.Version)
			}
			return nil
		},
	})
	return cmd
}

func (app *App) newStatsCommand() *cobra.Command {
	return &cobra.Command{
		Use:    "stats",
		Hidden: true,
		Short:  "Summarise the Terma coach from this machine's local log: nudges per kind, how often the agent wrote the line, snooze or off after a nudge, helped rate and estimated token cost",
		Args:   cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if !app.stateReady() {
				return errTornDown
			}
			fmt.Fprintln(cmd.OutOrStdout(), coach.FormatStats(coach.Summarize(coach.ReadRecords(app.stateDir))))
			return nil
		},
	}
}

func (app *App) newFollowCommand() *cobra.Command {
	return &cobra.Command{
		Use:    "follow [handle]",
		Hidden: true,
		Short:  "Add a developer's habits to the Terma coach's suggestions, or list who you follow",
		Args:   cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !app.stateReady() {
				return errTornDown
			}
			out := cmd.OutOrStdout()
			if len(args) == 1 {
				if err := coach.Follow(app.stateDir, args[0]); err != nil {
					return err
				}
				fmt.Fprintf(out, "Following @%s: the coach's suggestions now draw on their habits, from the next prompt.\n", coach.CleanHandle(args[0]))
				return nil
			}
			following := coach.Following(app.stateDir)
			if len(following) == 0 {
				if avail := coach.Available(); len(avail) > 0 {
					fmt.Fprintf(out, "You follow no one. You can follow @%s.\n", strings.Join(avail, ", @"))
				} else {
					fmt.Fprintln(out, "You follow no one.")
				}
				return nil
			}
			fmt.Fprintf(out, "You follow %d:\n", len(following))
			for _, h := range following {
				fmt.Fprintf(out, "  @%s\n", h)
			}
			return nil
		},
	}
}

func (app *App) newUnfollowCommand() *cobra.Command {
	return &cobra.Command{
		Use:    "unfollow <handle>",
		Hidden: true,
		Short:  "Stop adding a developer's habits to the Terma coach",
		Args:   cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !app.stateReady() {
				return errTornDown
			}
			if err := coach.Unfollow(app.stateDir, args[0]); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "Unfollowed @%s.\n", coach.CleanHandle(args[0]))
			return nil
		},
	}
}
