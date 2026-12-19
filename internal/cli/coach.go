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
		Short:  "Show, switch or reset the Terma coach guide and nudge frequency",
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
		Use:   "guide [use <path>|reset]",
		Short: "Show the coach guide, override it with a local one (a coach.md file or a folder holding one), or reset to the server guide",
		Args:  cobra.RangeArgs(0, 2),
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
