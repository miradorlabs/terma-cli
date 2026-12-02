package doctor

import (
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
)

const GitHooksOffStep = "Turn on commit hooks for the project in the Terma web app for commit-level accuracy; until then, which work landed is inferred from agent activity."

func GitHooksOff(p config.Policy, now time.Time) bool {
	return p.Validated() && !p.Expired(now) && !p.GitHooks && !p.AdmitsNone()
}
