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

const staleCoachSkill = "terma-coach"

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

func coachSummary(stateDir string, now time.Time, getenv func(string) string) string {
	at, on := notifications.Active(stateDir, now)
	switch {
	case coach.EnvOff(getenv):
		return "off (" + coach.OffEnv + "=off is set)"
	case at.IsZero():
		return "off (type `terma on` in an agent, or run `terma notifications on`)"
	case !on:
		return "paused (type `terma on` to resume)"
	}
	return fmt.Sprintf("on, guide v%d (type `terma off` to turn it off)", coach.Load(stateDir).Version)
}

func (app *App) newCoachCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:    "coach",
		Hidden: true,
		Short:  "Show, switch or reset the Terma coach pack",
	}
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
				d := coach.Load(app.stateDir)
				fmt.Fprintf(out, "coach pack %s v%d\n", d.ID, d.Version)
				return nil
			case len(args) == 2 && args[0] == "use":
				d, err := coach.UsePack(app.stateDir, args[1])
				if err != nil {
					return fmt.Errorf("use coach pack: %w", err)
				}
				fmt.Fprintf(out, "coach pack %s v%d is active; new sessions pick it up.\n", d.ID, d.Version)
				return nil
			case len(args) == 1 && args[0] == "reset":
				if err := coach.ResetPack(app.stateDir); err != nil {
					return fmt.Errorf("reset coach pack: %w", err)
				}
				d := coach.Load(app.stateDir)
				fmt.Fprintf(out, "coach pack %s v%d is active.\n", d.ID, d.Version)
				return nil
			}
			return fmt.Errorf("unknown pack command %q: use `pack`, `pack use <path>` or `pack reset`", strings.Join(args, " "))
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
