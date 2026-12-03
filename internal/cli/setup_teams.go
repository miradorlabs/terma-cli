package cli

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"time"

	"github.com/spf13/cobra"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/policy"
	"github.com/miradorlabs/terma-cli/internal/relay"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/relay/daemon"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

type setupBaseline struct {
	found       bool
	loadErr     error
	sameAccount bool
	state       routing.State
	expectPrev  *routing.Expect
}

type setupRefresh struct {
	refresh   routing.Refresh
	orgID     string
	authURL   string
	orgEpochs map[string]int64
}

type preFetchEntry struct {
	enrID  string
	epoch  int64
	hadPre bool
}

func (app *App) setupTeams(cmd *cobra.Command, cfg *config.Config, org *organization, disc *setupDiscovery, f setupFlags, ui *setupUI) (config.Policy, string, error) {
	ctx := cmd.Context()
	if err := app.gateRoutingActivation(); err != nil {
		return config.Policy{}, "", err
	}
	account := cfg.Account
	if !routing.ValidAccount(account) {
		return config.Policy{}, "", fmt.Errorf("invalid account %q for routing state", account)
	}
	if disc != nil && (disc.account != account || disc.profile != cfg.ProfileName) {
		return config.Policy{}, "", errSignInChanged
	}
	if disc != nil && !disc.stub {
		return app.commitDiscoveredTeams(ctx, cfg, account, disc, ui)
	}
	baseline := app.loadSetupBaseline(cfg.ProfileName, account)
	if disc != nil {
		baseline = disc.baseline
		if org == nil {
			org = &disc.org
		}
	}
	target, teamName, err := app.fetchSetupTarget(cmd, cfg, org, account, f.desktopGrant)
	if err != nil {
		if baseline.sameAccount && target.TeamID != "" && policy.Classify(err) == routing.OrgAccessLost {
			app.commitTargetOrgAccessLost(ctx, cfg, account, baseline, target)
		}
		return config.Policy{}, "", err
	}
	orgLabel := cmp.Or(cfg.OrganizationName, cfg.OrganizationID)
	if org != nil && org.Name != "" {
		orgLabel = org.Name
	}
	targets := []routing.Team{target}
	if stub := config.PolicyStub() != ""; !target.Personal || !stub {
		def, err := app.setupDefaultTeam(ctx, cfg, account, target)
		if err != nil {
			return config.Policy{}, "", err
		}
		isDefault := def.TeamID == target.TeamID
		if !stub {
			if err := listConflicts([]defaultObservation{{target.TeamID, isDefault, target.Policy}, {def.TeamID, true, def.Policy}}); err != nil {
				return config.Policy{}, "", err
			}
		}
		switch {
		case target.Personal && isDefault && def.Policy.Revision > target.Policy.Revision:
			targets = []routing.Team{def}
		case target.Personal:
		case isDefault:
			targets = []routing.Team{def}
		default:
			targets = append(targets, def)
		}
	}

	var refreshes []setupRefresh
	if baseline.sameAccount {
		skip := map[string]bool{}
		for _, t := range targets {
			skip[t.TeamID] = true
		}
		refreshes = app.refreshExistingTeams(ctx, cfg, account, baseline.state.Teams, skip, nil)
	}
	var committed routing.State
	var accountSwitched bool
	err = daemon.WithRoutingRelayGate(app.stateDir, app.version, func() error {
		var cerr error
		committed, accountSwitched, cerr = app.commitRoutingStateLocked(cfg.ProfileName, account, target.OrganizationID, baseline, targets, nil, refreshes, false)
		return cerr
	})
	if err != nil {
		return config.Policy{}, "", err
	}
	primary := committedPrimary(committed, target)
	if err := app.persistCommittedPolicies(committed); err != nil {
		return config.Policy{}, "", err
	}
	if err := app.recordSetupTeam(cfg, account, primary.OrganizationID, orgLabel, primary.TeamID, teamName); err != nil {
		return config.Policy{}, "", err
	}
	if accountSwitched || cfg.Policy.OrganizationID != primary.OrganizationID || cfg.Policy.AuthURL != primary.AuthURL {
		if dir, derr := daemon.Dir(app.stateDir); derr == nil {
			daemon.Stop(dir)
		}
	}
	ui.policyFetched(teamName, primary.Policy)
	ui.reportConflicts(committed, loadTeamNames(app.stateDir, cfg.ProfileName))
	return primary.Policy, teamName, nil
}

func (app *App) commitDiscoveredTeams(ctx context.Context, cfg *config.Config, account string, disc *setupDiscovery, ui *setupUI) (config.Policy, string, error) {
	baseline := disc.baseline

	targetTeams := make([]routing.Team, 0, len(disc.teams))
	skipTeams := make(map[string]bool, len(disc.teams))
	for _, dt := range disc.teams {
		targetTeams = append(targetTeams, dt.team)
		skipTeams[dt.team.TeamID] = true
	}

	var refreshes []setupRefresh
	if baseline.sameAccount {
		now := time.Now().UTC()
		inaccessibleSet := map[string]bool{}
		for _, orgID := range disc.inaccessibleOrgs {
			inaccessibleSet[orgID] = true
			if epochs := orgEpochSnapshot(baseline.state.Teams, orgID, cfg.AuthURL); len(epochs) > 0 {
				refreshes = append(refreshes, setupRefresh{
					refresh:   routing.Refresh{Failure: routing.OrgAccessLost, At: now},
					orgID:     orgID,
					authURL:   cfg.AuthURL,
					orgEpochs: epochs,
				})
			}
		}
		refreshes = append(refreshes, app.refreshExistingTeams(ctx, cfg, account, baseline.state.Teams, skipTeams, inaccessibleSet)...)
	}

	var committed routing.State
	var accountSwitched bool
	err := daemon.WithRoutingRelayGate(app.stateDir, app.version, func() error {
		var cerr error
		committed, accountSwitched, cerr = app.commitRoutingStateLocked(cfg.ProfileName, account, disc.org.ID, baseline, targetTeams, disc.untick, refreshes, false)
		return cerr
	})
	if err != nil {
		return config.Policy{}, "", err
	}
	if err := app.persistCommittedPolicies(committed); err != nil {
		return config.Policy{}, "", err
	}

	primaryDisc := disc.teams[0]
	if cfg.Team != "" {
		for _, dt := range disc.teams {
			if dt.team.TeamID == cfg.Team {
				primaryDisc = dt
				break
			}
		}
	}
	primary := committedPrimary(committed, primaryDisc.team)
	if err := app.recordSetupTeam(cfg, account, primary.OrganizationID, disc.org.Name, primary.TeamID, primaryDisc.teamName); err != nil {
		return config.Policy{}, "", err
	}
	if accountSwitched || cfg.Policy.OrganizationID != primary.OrganizationID || cfg.Policy.AuthURL != primary.AuthURL {
		if dir, derr := daemon.Dir(app.stateDir); derr == nil {
			daemon.Stop(dir)
		}
	}

	if len(committed.Teams) == 1 {
		ui.policyFetched(primaryDisc.teamName, primary.Policy)
	} else {
		ui.teamsConfigured(committed, disc.names)
	}
	for _, w := range disc.warnings {
		ui.Caution("Projects", w)
	}
	ui.reportConflicts(committed, disc.names)
	return primary.Policy, primaryDisc.teamName, nil
}

func (app *App) gateRoutingActivation() error {
	if err := daemon.EnsureRoutingRelay(app.stateDir, app.version); err != nil {
		return err
	}
	if app.stateDir != "" && !daemon.Running(claim.Dir(app.stateDir)) {
		_, _ = relay.PurgeOldOutbox(filepath.Join(claim.Dir(app.stateDir), relay.OutboxDir), time.Now())
	}
	return nil
}

func (app *App) loadSetupBaseline(profile, account string) setupBaseline {
	st, found, err := routing.Load(app.stateDir, profile)
	b := setupBaseline{found: found, loadErr: err}
	if found && err == nil {
		b.state = st
		b.sameAccount = st.Account == account
		consent := st.ExpectConsent()
		b.expectPrev = &consent
	}
	return b
}

func (app *App) fetchSetupTarget(cmd *cobra.Command, cfg *config.Config, org *organization, account string, desktopGrant bool) (routing.Team, string, error) {
	ctx := cmd.Context()
	orgID := cfg.OrganizationID
	if org != nil {
		orgID = org.ID
	}
	if config.PolicyStub() != "" {
		pol, err := app.policies().Fetch(ctx, cfg)
		if err != nil {
			return routing.Team{}, "", err
		}
		teamID := cmp.Or(cfg.ProjectID, cfg.Team, pol.TeamID, pol.DefaultProjectID, "stub")
		orgID = cmp.Or(orgID, pol.OrganizationID, "org_stub")
		authURL := cmp.Or(cfg.AuthURL, pol.AuthURL)
		personal := pol.Default || pol.Global() && !desktopGrant
		if pol.Global() && !personal {
			pol.Mode, pol.Repositories = config.ModeRepo, nil
		}
		if personal {
			teamID = cmp.Or(pol.DefaultProjectID, stubDefaultTeam)
			pol.Default, pol.DefaultKnown = true, true
		}
		pol.TeamID, pol.OrganizationID, pol.AuthURL = teamID, orgID, authURL
		return routing.Team{
			OrganizationID: orgID,
			AuthURL:        authURL,
			TeamID:         teamID,
			Personal:       personal,
			Policy:         pol,
		}, "", nil
	}
	cfg.OrganizationID = orgID
	teamName, err := app.selectPolicyTeam(cmd, cfg, false)
	if err != nil {
		return routing.Team{}, "", err
	}
	target := routing.Team{
		OrganizationID: orgID,
		AuthURL:        cfg.AuthURL,
		TeamID:         cfg.ProjectID,
	}
	pol, err := app.policies().FetchTeam(ctx, cfg, account, target)
	if err != nil {
		return target, teamName, err
	}
	target.Personal = pol.Default
	if !target.Personal && pol.Global() {
		pol.Mode, pol.Repositories = config.ModeRepo, nil
	}
	target.Policy = pol
	return target, teamName, nil
}

const stubDefaultTeam = "stub-default"

var errNoDefaultProject = errors.New("your Terma workspace has no default project, so sessions no project lists have nowhere to go. Signing in again does not create it: contact Terma support, then run `terma setup` again")

func (app *App) setupDefaultTeam(ctx context.Context, cfg *config.Config, account string, target routing.Team) (routing.Team, error) {
	if config.PolicyStub() != "" {
		pol := target.Policy
		pol.Mode, pol.Repositories, pol.Default, pol.DefaultKnown = config.ModeGlobal, nil, true, true
		pol.TeamID, pol.DefaultProjectID = stubDefaultTeam, stubDefaultTeam
		return routing.Team{OrganizationID: target.OrganizationID, AuthURL: target.AuthURL, TeamID: stubDefaultTeam, Personal: true, Policy: pol}, nil
	}
	client, err := app.newClient(cfg)
	if err != nil {
		return routing.Team{}, err
	}
	org, err := personalOrganization(ctx, client)
	if err != nil {
		return routing.Team{}, err
	}
	if org.ID != target.OrganizationID {
		return routing.Team{}, fmt.Errorf("project %s is not in your personal workspace", target.TeamID)
	}
	projects, err := availableProjects(ctx, client, target.OrganizationID)
	if err != nil {
		return routing.Team{}, err
	}
	i := slices.IndexFunc(projects, func(p project) bool { return p.IsDefault })
	if i < 0 {
		return routing.Team{}, errNoDefaultProject
	}
	def := routing.Team{OrganizationID: target.OrganizationID, AuthURL: target.AuthURL, TeamID: projects[i].ID, Personal: true}
	if def.Policy, err = app.policies().FetchTeam(ctx, cfg, account, def); err != nil {
		return routing.Team{}, err
	}
	return def, nil
}

func orgEpochSnapshot(teams []routing.Team, orgID, authURL string) map[string]int64 {
	epochs := make(map[string]int64)
	for _, sib := range teams {
		if sib.OrganizationID == orgID && sib.AuthURL == authURL {
			epochs[sib.EnrollmentID] = sib.Epoch
		}
	}
	return epochs
}

func (app *App) refreshExistingTeams(ctx context.Context, cfg *config.Config, account string, teams []routing.Team, skipTeams, skipOrgs map[string]bool) []setupRefresh {
	var out []setupRefresh
	for _, t := range teams {
		if skipTeams[t.TeamID] || skipOrgs[t.OrganizationID] || t.AuthURL != cfg.AuthURL {
			continue
		}
		orgEpochs := orgEpochSnapshot(teams, t.OrganizationID, t.AuthURL)
		ref, _ := app.policies().RefreshTeam(ctx, cfg, account, t)
		out = append(out, setupRefresh{
			refresh:   ref,
			orgID:     t.OrganizationID,
			authURL:   t.AuthURL,
			orgEpochs: orgEpochs,
		})
	}
	return out
}

func applySetupRefreshes(s *routing.State, refreshes []setupRefresh) error {
	for _, r := range refreshes {
		if r.refresh.Failure == routing.OrgAccessLost {
			s.ApplyOrgAccessLost(r.orgID, r.authURL, r.orgEpochs, r.refresh.At)
			continue
		}
		if _, err := s.ApplyRefresh(r.refresh); err != nil {
			return err
		}
	}
	return nil
}

func (app *App) commitTargetOrgAccessLost(ctx context.Context, cfg *config.Config, account string, b setupBaseline, target routing.Team) {
	app.commitInaccessibleOrgs(ctx, cfg, account, b, []string{target.OrganizationID})
}

func (app *App) commitInaccessibleOrgs(ctx context.Context, cfg *config.Config, account string, b setupBaseline, orgIDs []string) {
	skipOrgs := map[string]bool{}
	now := time.Now().UTC()
	var refreshes []setupRefresh
	for _, orgID := range orgIDs {
		skipOrgs[orgID] = true
		if epochs := orgEpochSnapshot(b.state.Teams, orgID, cfg.AuthURL); len(epochs) > 0 {
			refreshes = append(refreshes, setupRefresh{
				refresh:   routing.Refresh{Failure: routing.OrgAccessLost, At: now},
				orgID:     orgID,
				authURL:   cfg.AuthURL,
				orgEpochs: epochs,
			})
		}
	}
	refreshes = append(refreshes, app.refreshExistingTeams(ctx, cfg, account, b.state.Teams, nil, skipOrgs)...)
	if len(refreshes) == 0 {
		return
	}
	var committed routing.State
	err := daemon.WithRoutingRelayGate(app.stateDir, app.version, func() error {
		st, uerr := routing.Update(app.stateDir, cfg.ProfileName, routing.Expect{Account: account}, func(s *routing.State) error {
			if err := app.verifyActiveLane(cfg.ProfileName, account); err != nil {
				return err
			}
			return applySetupRefreshes(s, refreshes)
		})
		committed = st
		return uerr
	})
	if err == nil {
		_ = app.persistCommittedPolicies(committed)
	}
}
