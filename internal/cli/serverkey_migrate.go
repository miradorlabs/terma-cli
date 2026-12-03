package cli

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/miradorlabs/terma-cli/internal/account/keystore"
	"github.com/miradorlabs/terma-cli/internal/account/serverkey"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/relay/daemon"
	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/sendas"
)

var errServerKeyProfileMoved = errors.New("the server-key profile changed while its routing state was written")

func (app *App) migrateServerKeyRouting(context.Context) ([]string, error) {
	names, skipped := app.serverKeyProfilesToMigrate()
	if len(names) == 0 {
		return nil, skipped
	}
	var wrote []string
	err := daemon.WithRoutingRelayGate(app.stateDir, app.version, func() error {
		var err error
		wrote, err = app.writeServerKeyRouting(names)
		return err
	})
	return wrote, errors.Join(skipped, err)
}

func (app *App) serverKeyProfilesToMigrate() ([]string, error) {
	if app.stateDir == "" {
		return nil, nil
	}
	file, err := config.LoadFile(app.dir)
	if err != nil {
		return nil, err
	}
	var names []string
	var errs []error
	for name, p := range file.Profiles {
		if p == nil || !p.ServerKeySignIn {
			continue
		}
		_, found, err := routing.Load(app.stateDir, name)
		if err != nil {
			errs = append(errs, fmt.Errorf("profile %s: %w", name, err))
			continue
		}
		if found {
			continue
		}
		if _, ok := app.serverKeyProject(name); ok {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names, errors.Join(errs...)
}

func (app *App) writeServerKeyRouting(names []string) ([]string, error) {
	var wrote []string
	var errs []error
	for _, name := range names {
		path, ok, err := app.migrateServerKeyProfile(name)
		if err != nil {
			errs = append(errs, fmt.Errorf("profile %s: %w", name, err))
		} else if ok {
			wrote = append(wrote, path)
		}
	}
	return wrote, errors.Join(errs...)
}

func (app *App) serverKeyProject(name string) (routing.Project, bool) {
	cfg, err := app.loadProfileConfig(name)
	if err != nil || !cfg.ServerKeySignIn || cfg.Project == "" || cfg.OrganizationID == "" || cfg.AuthURL == "" || cfg.AuthURL != cfg.ServerKeyAuthURL {
		return routing.Project{}, false
	}
	pol, ok, err := config.ReadPolicy(app.stateDir, cfg.Project)
	if err != nil || !ok || pol.OrganizationID != cfg.OrganizationID || pol.AuthURL != cfg.AuthURL {
		return routing.Project{}, false
	}
	if key, err := keystore.Get(app.dir, cfg.Project); err != nil || !serverkey.Is(key) {
		return routing.Project{}, false
	}
	if pol.Global() {
		pol.Mode, pol.Repositories = config.ModeRepo, nil
	}
	return routing.Project{OrganizationID: cfg.OrganizationID, AuthURL: cfg.AuthURL, ProjectID: cfg.Project, Policy: pol}, true
}

func (app *App) migrateServerKeyProfile(name string) (string, bool, error) {
	target, ok := app.serverKeyProject(name)
	if !ok {
		return "", false, nil
	}
	if _, found, err := routing.Load(app.stateDir, name); found || err != nil {
		return "", false, nil
	}
	st, err := routing.Create(app.stateDir, name, sendas.NoPersonLane, func(s *routing.State) error {
		if now, ok := app.serverKeyProject(name); !ok || now.ProjectID != target.ProjectID || now.OrganizationID != target.OrganizationID || now.AuthURL != target.AuthURL {
			return errServerKeyProfileMoved
		}
		_, err := s.Select(target)
		return err
	})
	switch {
	case errors.Is(err, routing.ErrStateExists), errors.Is(err, errServerKeyProfileMoved):
		return "", false, nil
	case err != nil:
		return "", false, err
	}
	if err := app.persistCommittedPolicies(st); err != nil {
		return "", false, err
	}
	path, err := routing.StatePath(app.stateDir, name)
	return path, err == nil, err
}
