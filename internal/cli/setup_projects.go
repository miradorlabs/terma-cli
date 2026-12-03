package cli

import (
	"cmp"
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/miradorlabs/terma-cli/internal/account/auth"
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

func (app *App) setupProjects(cmd *cobra.Command, cfg *config.Config, org *organization, disc *setupDiscovery, f setupFlags, ui *setupUI) (config.Policy, string, error) {
	ctx := cmd.Context()
	if err := app.gateRoutingActivation(); err != nil {
		return config.Policy{}, "", err
	}
	account := cfg.Account
	if !routing.ValidAccount(account) {
		return config.Policy{}, "", fmt.Errorf("invalid account %q for routing state", account)
	}
	if disc != nil && !disc.stub {
		return app.commitDiscoveredProjects(ctx, cfg, account, disc, ui)
	}
	baseline := app.loadSetupBaseline(cfg.ProfileName, account)
	if disc != nil {
		baseline = disc.baseline
		if org == nil && len(disc.orgs) == 1 {
			o := disc.orgs[0]
			org = &o
		}
	}
	target, projectName, err := app.fetchSetupTarget(cmd, cfg, org, account, f.desktopGrant)
	if err != nil {
		if baseline.sameAccount && target.ProjectID != "" && policy.Classify(err) == routing.OrgAccessLost {
			app.commitTargetOrgAccessLost(ctx, cfg, account, baseline, target)
		}
		return config.Policy{}, "", err
	}
	orgLabel := cmp.Or(cfg.OrganizationName, cfg.OrganizationID)
	if org != nil && org.Name != "" {
		orgLabel = org.Name
	}

	var refreshes []setupRefresh
	if baseline.sameAccount {
		refreshes = app.refreshExistingProjects(ctx, cfg, account, baseline.state.Projects, map[string]bool{target.ProjectID: true}, nil)
	}
	var committed routing.State
	var accountSwitched bool
	err = daemon.WithRoutingRelayGate(app.stateDir, app.version, func() error {
		var cerr error
		committed, accountSwitched, cerr = app.commitRoutingStateLocked(cfg.ProfileName, account, baseline, []routing.Project{target}, nil, refreshes, false)
		return cerr
	})
	if err != nil {
		return config.Policy{}, "", err
	}
	primary := committedPrimary(committed, target)
	if primary.Personal {
		projectName = personalLabel
	}
	if err := app.persistCommittedPolicies(committed); err != nil {
		return config.Policy{}, "", err
	}
	if err := app.recordSetupProject(cfg, account, primary.OrganizationID, orgLabel, primary.ProjectID, projectName); err != nil {
		return config.Policy{}, "", err
	}
	if accountSwitched || cfg.Policy.OrganizationID != primary.OrganizationID || cfg.Policy.AuthURL != primary.AuthURL {
		if dir, derr := daemon.Dir(app.stateDir); derr == nil {
			daemon.Stop(dir)
		}
	}
	ui.policyFetched(projectName, primary.Policy)
	ui.reportConflicts(committed, loadProjectNames(app.stateDir, cfg.ProfileName))
	return primary.Policy, projectName, nil
}

func (app *App) commitDiscoveredProjects(ctx context.Context, cfg *config.Config, account string, disc *setupDiscovery, ui *setupUI) (config.Policy, string, error) {
	baseline := disc.baseline

	targetProjects := make([]routing.Project, 0, len(disc.projects))
	skipProjects := make(map[string]bool, len(disc.projects))
	for _, dt := range disc.projects {
		targetProjects = append(targetProjects, dt.project)
		skipProjects[dt.project.ProjectID] = true
	}

	var refreshes []setupRefresh
	if baseline.sameAccount {
		now := time.Now().UTC()
		inaccessibleSet := map[string]bool{}
		for _, orgID := range disc.inaccessibleOrgs {
			inaccessibleSet[orgID] = true
			if epochs := orgEpochSnapshot(baseline.state.Projects, orgID, cfg.AuthURL); len(epochs) > 0 {
				refreshes = append(refreshes, setupRefresh{
					refresh:   routing.Refresh{Failure: routing.OrgAccessLost, At: now},
					orgID:     orgID,
					authURL:   cfg.AuthURL,
					orgEpochs: epochs,
				})
			}
		}
		refreshes = append(refreshes, app.refreshExistingProjects(ctx, cfg, account, baseline.state.Projects, skipProjects, inaccessibleSet)...)
	}

	var committed routing.State
	var accountSwitched bool
	err := daemon.WithRoutingRelayGate(app.stateDir, app.version, func() error {
		var cerr error
		committed, accountSwitched, cerr = app.commitRoutingStateLocked(cfg.ProfileName, account, baseline, targetProjects, disc.untick, refreshes, false)
		return cerr
	})
	if err != nil {
		return config.Policy{}, "", err
	}
	if err := app.persistCommittedPolicies(committed); err != nil {
		return config.Policy{}, "", err
	}

	primaryDisc := disc.projects[0]
	if cfg.Project != "" {
		for _, dt := range disc.projects {
			if dt.project.ProjectID == cfg.Project {
				primaryDisc = dt
				break
			}
		}
	}
	primary := committedPrimary(committed, primaryDisc.project)
	if primary.Personal {
		primaryDisc.projectName = personalLabel
	}
	if err := app.recordSetupProject(cfg, account, primary.OrganizationID, primaryDisc.orgName, primary.ProjectID, primaryDisc.projectName); err != nil {
		return config.Policy{}, "", err
	}
	if accountSwitched || cfg.Policy.OrganizationID != primary.OrganizationID || cfg.Policy.AuthURL != primary.AuthURL {
		if dir, derr := daemon.Dir(app.stateDir); derr == nil {
			daemon.Stop(dir)
		}
	}

	if len(committed.Projects) == 1 && len(disc.orgs) == 1 {
		ui.policyFetched(primaryDisc.projectName, primary.Policy)
	} else {
		ui.projectsConfigured(disc.orgs, committed, disc.names)
	}
	for _, w := range disc.warnings {
		ui.Caution("Projects", w)
	}
	ui.reportConflicts(committed, disc.names)
	return primary.Policy, primaryDisc.projectName, nil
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
		b.expectPrev = &routing.Expect{Account: st.Account, StateID: st.StateID}
	}
	return b
}

func (app *App) fetchSetupTarget(cmd *cobra.Command, cfg *config.Config, org *organization, account string, desktopGrant bool) (routing.Project, string, error) {
	ctx := cmd.Context()
	personal := org != nil && strings.EqualFold(org.Type, "personal")
	if desktopGrant && personal {
		return routing.Project{}, "", &auth.GrantError{
			Code:    auth.GrantBadInput,
			Message: "Personal cannot be enabled via --desktop-grant; run `terma setup` interactively",
		}
	}
	if config.PolicyStub() != "" {
		pol, err := app.policies().Fetch(ctx, cfg)
		if err != nil {
			return routing.Project{}, "", err
		}
		projectID := cmp.Or(cfg.ProjectID, cfg.Project, pol.ProjectID, pol.DefaultProjectID, "stub")
		orgID := cmp.Or(cfg.OrganizationID, pol.OrganizationID, "org_stub")
		authURL := cmp.Or(cfg.AuthURL, pol.AuthURL)
		if pol.Global() && !personal {
			if desktopGrant {
				pol.Mode, pol.Repositories = config.ModeRepo, nil
			} else {
				personal = true
				orgID = "org_personal_stub"
			}
		}
		pol.ProjectID, pol.OrganizationID, pol.AuthURL = projectID, orgID, authURL
		return routing.Project{
			OrganizationID: orgID,
			AuthURL:        authURL,
			ProjectID:      projectID,
			Personal:       personal,
			Policy:         pol,
		}, "", nil
	}
	projectName, err := app.selectPolicyProject(cmd, cfg, false)
	if err != nil {
		return routing.Project{}, "", err
	}
	target := routing.Project{
		OrganizationID: cfg.OrganizationID,
		AuthURL:        cfg.AuthURL,
		ProjectID:      cfg.ProjectID,
		Personal:       personal,
	}
	pol, err := app.policies().FetchProject(ctx, cfg, account, target)
	if err != nil {
		return target, projectName, err
	}
	if !personal && pol.Global() {
		pol.Mode, pol.Repositories = config.ModeRepo, nil
	}
	target.Policy = pol
	return target, projectName, nil
}

func orgEpochSnapshot(projects []routing.Project, orgID, authURL string) map[string]int64 {
	epochs := make(map[string]int64)
	for _, sib := range projects {
		if sib.OrganizationID == orgID && sib.AuthURL == authURL {
			epochs[sib.EnrollmentID] = sib.Epoch
		}
	}
	return epochs
}

func (app *App) refreshExistingProjects(ctx context.Context, cfg *config.Config, account string, projects []routing.Project, skipProjects, skipOrgs map[string]bool) []setupRefresh {
	var out []setupRefresh
	for _, t := range projects {
		if skipProjects[t.ProjectID] || skipOrgs[t.OrganizationID] || t.AuthURL != cfg.AuthURL {
			continue
		}
		orgEpochs := orgEpochSnapshot(projects, t.OrganizationID, t.AuthURL)
		ref, _ := app.policies().RefreshProject(ctx, cfg, account, t)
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

func (app *App) commitTargetOrgAccessLost(ctx context.Context, cfg *config.Config, account string, b setupBaseline, target routing.Project) {
	app.commitInaccessibleOrgs(ctx, cfg, account, b, []string{target.OrganizationID})
}

func (app *App) commitInaccessibleOrgs(ctx context.Context, cfg *config.Config, account string, b setupBaseline, orgIDs []string) {
	skipOrgs := map[string]bool{}
	now := time.Now().UTC()
	var refreshes []setupRefresh
	for _, orgID := range orgIDs {
		skipOrgs[orgID] = true
		if epochs := orgEpochSnapshot(b.state.Projects, orgID, cfg.AuthURL); len(epochs) > 0 {
			refreshes = append(refreshes, setupRefresh{
				refresh:   routing.Refresh{Failure: routing.OrgAccessLost, At: now},
				orgID:     orgID,
				authURL:   cfg.AuthURL,
				orgEpochs: epochs,
			})
		}
	}
	refreshes = append(refreshes, app.refreshExistingProjects(ctx, cfg, account, b.state.Projects, nil, skipOrgs)...)
	if len(refreshes) == 0 {
		return
	}
	var committed routing.State
	err := daemon.WithRoutingRelayGate(app.stateDir, app.version, func() error {
		st, uerr := routing.Update(app.stateDir, cfg.ProfileName, routing.Expect{Account: account}, func(s *routing.State) error {
			if err := app.verifyActiveLane(account); err != nil {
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
