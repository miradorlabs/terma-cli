package cli

import (
	"fmt"
	"path/filepath"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/destination"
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

func (app *App) setupProjects(cfg *config.Config, disc *setupDiscovery, ui *setupUI) (config.Policy, string, error) {
	if err := app.gateRoutingActivation(); err != nil {
		return config.Policy{}, "", err
	}
	account := cfg.Account
	if !routing.ValidAccount(account) {
		return config.Policy{}, "", fmt.Errorf("invalid account %q for routing state", account)
	}
	target := disc.project
	var primary routing.Project
	var accountSwitched bool
	err := app.withSetupGate(func() error {
		committed, switched, err := app.commitRoutingStateLocked(cfg.ProfileName, account, disc.baseline, target)
		if err != nil {
			return err
		}
		if err := app.persistCommittedPolicies(committed); err != nil {
			return err
		}
		primary, accountSwitched = committedPrimary(committed, target), switched
		ws := disc.workspace
		if err := app.recordSetupProject(cfg, account, primary.OrganizationID, ws.org.Name, primary.ProjectID, config.PersonalProjectName); err != nil {
			return err
		}
		names := loadProjectNames(app.stateDir, cfg.ProfileName)
		names.org(ws.org.ID, ws.org.Name)
		names.project(ws.project.ID, ws.project.Name)
		names.save(app.stateDir, cfg.ProfileName)
		return config.MarkStateReady(app.stateDir)
	})
	if err != nil {
		return config.Policy{}, "", err
	}
	if accountSwitched || cfg.Policy.OrganizationID != primary.OrganizationID || cfg.Policy.AuthURL != primary.AuthURL {
		if dir, derr := daemon.Dir(app.stateDir); derr == nil {
			daemon.Stop(dir)
		}
	}
	label := "Sending to"
	if primary.Policy.AdmitsNone() {
		label = "Destination"
	}
	ui.Summary(label, destination.UserProfile)
	ui.policyFetched("", primary.Policy)
	return primary.Policy, destination.UserProfile, nil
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

func (app *App) withSetupGate(fn func() error) error {
	return daemon.WithRoutingRelayGate(app.stateDir, app.version, func() error {
		if err := app.replaceOldState(); err != nil {
			return err
		}
		return fn()
	})
}

func (app *App) loadSetupBaseline(profile, account string) setupBaseline {
	if !app.stateReady() {
		return setupBaseline{}
	}
	st, found, err := routing.Load(app.stateDir, profile)
	b := setupBaseline{found: found, loadErr: err}
	if found && err == nil {
		b.state = st
		b.sameAccount = st.Account == account
		b.expectPrev = &routing.Expect{Account: st.Account, StateID: st.StateID}
	}
	return b
}
