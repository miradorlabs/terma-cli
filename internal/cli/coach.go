package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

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
