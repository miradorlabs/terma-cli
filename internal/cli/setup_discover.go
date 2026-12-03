package cli

import (
	"cmp"
	"context"
	"fmt"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/account/api"
	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

type setupDiscovery struct {
	org         organization
	project     routing.Project
	projectName string
	baseline    setupBaseline
}

func (app *App) discoverSetup(ctx context.Context, cfg *config.Config, cred *auth.Credential, ws workspace, wantOrg orgRef) (*setupDiscovery, error) {
	if !wantOrg.empty() && wantOrg.ID != ws.org.ID && !strings.EqualFold(wantOrg.Name, ws.org.Name) {
		return nil, fmt.Errorf("--org %s is not your personal organization (%s)", wantOrg, cmp.Or(ws.org.Name, ws.org.ID))
	}
	if cfg.ProjectID != "" && cfg.ProjectID != ws.project.ID {
		return nil, fmt.Errorf("project %s is not your personal workspace's project (%s)", cfg.ProjectID, ws.project.ID)
	}
	if err := recordOrganization(app.dir, cfg.ProfileName, cred, &ws.org); err != nil {
		return nil, err
	}
	names := loadProjectNames(app.stateDir, cfg.ProfileName)
	names.org(ws.org.ID, ws.org.Name)
	names.project(ws.project.ID, ws.project.Name)
	names.save(app.stateDir, cfg.ProfileName)

	disc := &setupDiscovery{
		org:         ws.org,
		projectName: cmp.Or(ws.project.Name, ws.project.ID),
		baseline:    app.loadSetupBaseline(cfg.ProfileName, cfg.Account),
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
