package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/doctor"
	"github.com/miradorlabs/terma-cli/internal/relay"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/relay/daemon"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

func (app *App) routingFacts(cfg *config.Config) *doctor.Routing {
	st, ok, err := routing.Load(app.stateDir, cfg.ProfileName)
	names := app.routeNames(cfg)
	r := &doctor.Routing{
		State:              st,
		Err:                err,
		Missing:            err == nil && !ok,
		ActiveAccount:      app.profileLane(cfg),
		ServerKey:          cfg.ServerKeySignIn,
		SingleProjectLabel: doctor.ProjectLabel(cfg),
		Projects:           names.Projects,
		Orgs:               names.Orgs,
	}
	r.Blocked = relayBlocked(app.stateDir)
	return r
}

func (app *App) routeNames(cfg *config.Config) projectNames {
	names := loadProjectNames(app.stateDir, cfg.ProfileName)
	if cfg.Project != "" && cfg.ProjectName != "" && names.Projects[cfg.Project] == "" {
		names.Projects[cfg.Project] = cfg.ProjectName
	}
	if cfg.OrganizationID != "" && cfg.OrganizationName != "" && names.Orgs[cfg.OrganizationID] == "" {
		names.Orgs[cfg.OrganizationID] = cfg.OrganizationName
	}
	return names
}

func relayBlocked(stateDir string) (blocked map[string]int) {
	data, err := os.ReadFile(filepath.Join(claim.Dir(stateDir), daemon.StatsFile))
	if err != nil {
		return nil
	}
	var snap relay.Snapshot
	if json.Unmarshal(data, &snap) != nil {
		return nil
	}
	for k, v := range snap.Blocked {
		if strings.HasPrefix(k, "mixed:") {
			continue
		}
		if blocked == nil {
			blocked = map[string]int{}
		}
		blocked[k] += v
	}
	return blocked
}
