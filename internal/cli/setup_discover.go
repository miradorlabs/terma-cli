package cli

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/miradorlabs/terma-cli/internal/account/api"
	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

type discoveredTeam struct {
	team        routing.Team
	teamName    string
	description string
}

type setupDiscovery struct {
	account, profile string
	org              organization
	teams            []discoveredTeam
	names            teamNames
	inaccessibleOrgs []string
	warnings         []string
	scoped           bool
	stub             bool
	baseline         setupBaseline
	untick           map[string]bool
}

func (app *App) discoverSetup(ctx context.Context, cmd *cobra.Command, cfg *config.Config, cred *auth.Credential, wantTeam string) (*setupDiscovery, error) {
	if cred == nil || cred.Account() != cfg.Account {
		return nil, errSignInChanged
	}
	baseline := app.loadSetupBaseline(cfg.ProfileName, cfg.Account)
	client, err := api.New(cfg, api.Options{Version: app.version, Credential: cred})
	if err != nil {
		return nil, err
	}

	sp := app.startSpinner(cmd.ErrOrStderr())
	defer sp.Stop()
	sp.Start("Fetching projects…")

	org, err := personalOrganization(ctx, client)
	if err != nil {
		return nil, fmt.Errorf("find your personal workspace: %w", err)
	}
	names := loadTeamNames(app.stateDir, cfg.ProfileName)
	disc := &setupDiscovery{account: cfg.Account, profile: cfg.ProfileName, org: org, names: names, scoped: wantTeam != "", baseline: baseline}

	if config.PolicyStub() != "" {
		if err := recordOrganization(app.dir, cfg.ProfileName, cred, &org); err != nil {
			return nil, err
		}
		disc.stub = true
		return disc, nil
	}

	listed := app.fetchTeams(ctx, client, cfg.AuthURL, org.ID)
	var obs []defaultObservation
	for _, p := range listed.teams {
		if p.err == nil {
			obs = append(obs, defaultObservation{teamID: p.ID, listed: &p.IsDefault, policy: p.policy})
		}
	}
	if err := app.observeDefaults(cfg.ProfileName, cfg.Account, obs); err != nil {
		return nil, err
	}
	disc.teams, disc.warnings = discoveredTeams(listed, &disc.names, cfg.AuthURL, org.ID)
	if orgNotAccessibleErr(listed.err) || slices.ContainsFunc(listed.teams, func(p listedTeam) bool { return orgNotAccessibleErr(p.err) }) {
		disc.inaccessibleOrgs = []string{org.ID}
	}
	disc.names.save(app.stateDir, cfg.ProfileName)

	if len(disc.inaccessibleOrgs) > 0 {
		if baseline.sameAccount {
			app.commitInaccessibleOrgs(ctx, cfg, cfg.Account, baseline, disc.inaccessibleOrgs)
		}
		return nil, fmt.Errorf("could not load projects: %s", orgInaccessibleNote)
	}
	if len(disc.teams) == 0 {
		if len(disc.warnings) > 0 {
			return nil, fmt.Errorf("could not load projects: %s", strings.Join(disc.warnings, "; "))
		}
		return nil, errNoDefaultProject
	}
	di := slices.IndexFunc(disc.teams, func(dt discoveredTeam) bool { return dt.team.Personal })
	if di < 0 {
		if len(disc.warnings) > 0 {
			return nil, fmt.Errorf("could not load your default project: %s", strings.Join(disc.warnings, "; "))
		}
		return nil, errNoDefaultProject
	}
	def := disc.teams[di]

	if wantTeam != "" {
		projects := make([]project, 0, len(disc.teams))
		for _, dt := range disc.teams {
			projects = append(projects, project{ID: dt.team.TeamID, Name: dt.teamName})
		}
		matched, err := matchProject(projects, wantTeam)
		if err != nil {
			return nil, err
		}
		idx := slices.IndexFunc(disc.teams, func(dt discoveredTeam) bool { return dt.team.TeamID == matched.ID })
		disc.teams = []discoveredTeam{disc.teams[idx]}
		if idx != di {
			disc.teams = append(disc.teams, def)
		}
	}

	return disc, nil
}

func discoveredTeams(listed listedOrg, names *teamNames, authURL, orgID string) ([]discoveredTeam, []string) {
	switch {
	case orgNotAccessibleErr(listed.err):
		return nil, []string{orgInaccessibleNote}
	case listed.err != nil:
		return nil, []string{fmt.Sprintf("projects could not be listed (%v)", listed.err)}
	}
	var teams []discoveredTeam
	var warnings []string
	for _, p := range listed.teams {
		names.team(p.ID, p.Name)
		switch {
		case teamNotFound(p.err):
			continue
		case orgNotAccessibleErr(p.err):
			warnings = append(warnings, fmt.Sprintf("%s: %s", cmp.Or(p.Name, p.ID), orgInaccessibleNote))
			continue
		case p.err != nil:
			warnings = append(warnings, fmt.Sprintf("%s: policy could not be read (%v)", cmp.Or(p.Name, p.ID), p.err))
			continue
		}
		personal := p.policy.Default
		pol := p.policy
		if !personal && pol.Global() {
			pol.Mode, pol.Repositories = config.ModeRepo, nil
		}
		teams = append(teams, discoveredTeam{
			team: routing.Team{
				OrganizationID: orgID,
				AuthURL:        authURL,
				TeamID:         p.ID,
				Personal:       personal,
				Policy:         pol,
			},
			teamName:    cmp.Or(p.Name, p.ID),
			description: p.Description,
		})
	}
	return teams, warnings
}
