package cli

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/miradorlabs/terma-cli/internal/account/api"
	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/policy"
	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/sendas"
)

func (app *App) relayDefaultTeam(ctx context.Context, cfg *config.Config, account string) (routing.Team, error) {
	switch {
	case cfg == nil || cfg.ServerKeySignIn || account == "" || account == sendas.NoPersonLane:
		return routing.Team{}, errors.New("only a person's profile has a default project")
	case config.PolicyStub() != "":
		return routing.Team{}, errors.New("the default project is not looked up under TERMA_POLICY_STUB")
	}
	scoped := *cfg
	scoped.APIKey, scoped.ProjectID = "", ""
	cred, err := auth.LoadCredential(scoped.Dir, scoped.ProfileName)
	if err != nil {
		return routing.Team{}, err
	}
	if cred.Account() != account {
		return routing.Team{}, fmt.Errorf("%w: the default project is looked up only with the routing state's own sign-in", policy.ErrCredentialAccount)
	}
	client, err := api.New(&scoped, api.Options{Version: app.version, Credential: cred})
	if err != nil {
		return routing.Team{}, err
	}
	org, err := personalOrganization(ctx, client)
	if err != nil {
		return routing.Team{}, err
	}
	projects, err := fetchProjects(ctx, client, org.ID)
	if err != nil {
		return routing.Team{}, err
	}
	i := slices.IndexFunc(projects, func(p project) bool { return p.IsDefault })
	if i < 0 {
		return routing.Team{}, errNoDefaultProject
	}
	pol, err := fetchTeamPolicy(ctx, client, scoped.AuthURL, org.ID, projects[i].ID)
	if err != nil {
		return routing.Team{}, err
	}
	if !pol.Default {
		return routing.Team{}, routing.ErrDefaultContradiction
	}
	return routing.Team{OrganizationID: org.ID, AuthURL: scoped.AuthURL, TeamID: projects[i].ID, Personal: true, Policy: pol}, nil
}

func (app *App) liveAccount(cfg *config.Config) string {
	if cfg == nil {
		return ""
	}
	return auth.Account(cfg.Dir, cfg.ProfileName, cfg.AuthURL)
}
