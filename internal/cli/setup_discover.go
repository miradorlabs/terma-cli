package cli

import (
	"cmp"
	"context"
	"fmt"

	"github.com/miradorlabs/terma-cli/internal/account/api"
	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

type setupDiscovery struct {
	workspace workspace
	project   routing.Project
	baseline  setupBaseline
}

func matchSetupWorkspace(ws workspace, wantOrg orgRef, wantProject string) error {
	if !wantOrg.empty() && !wantOrg.names(ws.org) {
		return fmt.Errorf("--org %s is not your personal organization (%s)", wantOrg, cmp.Or(ws.org.Name, ws.org.ID))
	}
	if wantProject != "" && wantProject != ws.project.ID {
		return fmt.Errorf("project %s is not your personal workspace's project (%s)", wantProject, ws.project.ID)
	}
	return nil
}

func (app *App) discoverSetup(ctx context.Context, cfg *config.Config, cred *auth.Credential, ws workspace) (*setupDiscovery, error) {
	disc := &setupDiscovery{
		workspace: ws,
		baseline:  app.loadSetupBaseline(cfg.ProfileName, cfg.Account),
	}
	pol, err := app.fetchSetupPolicy(ctx, cfg, cred, ws)
	if err != nil {
		return nil, fmt.Errorf("read your project's collection policy: %w", err)
	}
	disc.project = routing.Project{
		OrganizationID: ws.org.ID,
		AuthURL:        cfg.AuthURL,
		ProjectID:      ws.project.ID,
		Personal:       true,
		Policy:         pol,
	}
	return disc, nil
}

func (app *App) fetchSetupPolicy(ctx context.Context, cfg *config.Config, cred *auth.Credential, ws workspace) (config.Policy, error) {
	if config.PolicyStub() != "" {
		pol, err := app.policies().Fetch(ctx, cfg)
		pol.ProjectID, pol.OrganizationID, pol.AuthURL = ws.project.ID, ws.org.ID, cfg.AuthURL
		return pol, err
	}
	client, err := api.New(cfg, api.Options{Version: app.version, Credential: cred})
	if err != nil {
		return config.Policy{}, err
	}
	return fetchProjectPolicy(ctx, client, cfg.AuthURL, ws.org.ID, ws.project.ID)
}
