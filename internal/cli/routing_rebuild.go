package cli

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/relay/daemon"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

func (app *App) migrateRouting(ctx context.Context) ([]string, error) {
	wrote, err := app.migrateServerKeyRouting(ctx)
	rebuilt, rerr := app.rebuildRoutingStates(ctx)
	return append(wrote, rebuilt...), errors.Join(err, rerr)
}

func (app *App) rebuildRoutingStates(ctx context.Context) ([]string, error) {
	if app.stateDir == "" {
		return nil, nil
	}
	file, err := config.LoadFile(app.dir)
	if err != nil {
		return nil, nil
	}
	var names []string
	for name, p := range file.Profiles {
		if p == nil || p.ServerKeySignIn {
			continue
		}
		if st, found, err := routing.LoadForRebuild(app.stateDir, name); err == nil && found && st.Rebuild() {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	var wrote []string
	var errs []error
	for _, name := range names {
		path, ok, err := app.rebuildProfileRouting(ctx, name)
		switch {
		case err != nil:
			errs = append(errs, fmt.Errorf("profile %s: %w", name, err))
		case ok:
			wrote = append(wrote, path)
		}
	}
	return wrote, errors.Join(errs...)
}

func (app *App) rebuildProfileRouting(ctx context.Context, name string) (string, bool, error) {
	old, found, err := routing.LoadForRebuild(app.stateDir, name)
	if err != nil || !found || !old.Rebuild() {
		return "", false, err
	}
	cfg, err := app.loadProfileConfig(name)
	if err != nil {
		return "", false, err
	}
	if cfg.APIKey != "" || cfg.ServerKeySignIn || cfg.Account != old.Account || auth.Account(app.dir, name, cfg.AuthURL) != old.Account {
		return "", false, nil
	}
	client, err := app.teamsAPIClient(cfg, old.Account)
	if err != nil {
		return "", false, err
	}
	org, err := personalOrganization(ctx, client)
	if err != nil {
		return "", false, err
	}
	names := loadTeamNames(app.stateDir, name)
	discovered, warnings := discoveredTeams(app.fetchTeams(ctx, client, cfg.AuthURL, org.ID), &names, cfg.AuthURL, org.ID)
	names.save(app.stateDir, name)
	if len(warnings) > 0 {
		return "", false, fmt.Errorf("could not load your projects: %s", strings.Join(warnings, "; "))
	}
	targets := slices.DeleteFunc(discovered, func(dt discoveredTeam) bool {
		return !dt.team.Personal && !slices.ContainsFunc(old.Teams, func(t routing.Team) bool { return t.TeamID == dt.team.TeamID })
	})
	if !slices.ContainsFunc(targets, func(dt discoveredTeam) bool { return dt.team.Personal }) {
		return "", false, errors.New("your default project is not listed: run `terma setup`")
	}

	var st routing.State
	g := old.Generation
	expect := routing.Expect{Account: old.Account, StateID: old.StateID, Generation: &g}
	err = daemon.WithRoutingRelayGate(app.stateDir, app.version, func() error {
		var rerr error
		st, rerr = routing.Replace(app.stateDir, name, &expect, old.Account, func(s *routing.State) error {
			if auth.Account(app.dir, name, cfg.AuthURL) != old.Account {
				return fmt.Errorf("%w: this machine signed in as another account while its routing state was rebuilt", routing.ErrAccountMismatch)
			}
			for _, dt := range targets {
				if _, err := s.Select(dt.team); err != nil {
					return err
				}
			}
			return nil
		})
		return rerr
	})
	if errors.Is(err, routing.ErrStaleGeneration) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	if err := app.persistCommittedPolicies(st); err != nil {
		return "", false, err
	}
	primary := targets[slices.IndexFunc(targets, func(dt discoveredTeam) bool { return dt.team.Personal })]
	if i := slices.IndexFunc(targets, func(dt discoveredTeam) bool { return dt.team.TeamID == cfg.Team }); i >= 0 {
		primary = targets[i]
	}
	if err := app.recordSetupTeam(cfg, old.Account, org.ID, org.Name, primary.team.TeamID, cmp.Or(primary.teamName, primary.team.TeamID)); err != nil {
		return "", false, err
	}
	if cfg.Policy.OrganizationID != org.ID {
		if dir, derr := daemon.Dir(app.stateDir); derr == nil {
			daemon.Stop(dir)
		}
	}
	path, err := routing.StatePath(app.stateDir, name)
	return path, err == nil, err
}
