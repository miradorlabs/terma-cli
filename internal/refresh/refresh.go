package refresh

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookmgr"
	"github.com/miradorlabs/terma-cli/internal/selfupdate"
)

type Refresher struct {
	StateDir     string
	Agents       *agents.Registry
	Version      string
	RelayService func(ctx context.Context) (path string, changed bool, err error)
	Migrate      func(ctx context.Context) (wrote []string, err error)
}

func (r Refresher) machine(ctx context.Context) ([]string, error) {
	changed, err := r.Machine()
	var serviceErr error
	if r.RelayService != nil {
		var path string
		var ok bool
		if path, ok, serviceErr = r.RelayService(ctx); serviceErr != nil {
			err = errors.Join(err, fmt.Errorf("relay service: %w", serviceErr))
		} else if ok {
			changed = append(changed, path)
		}
	}
	if r.Migrate != nil && serviceErr == nil {
		wrote, migrateErr := r.Migrate(ctx)
		changed = append(changed, wrote...)
		if migrateErr != nil {
			err = errors.Join(err, fmt.Errorf("state of an earlier version: %w", migrateErr))
		}
	}
	return changed, err
}

func (r Refresher) Machine() ([]string, error) {
	var changed []string
	var errs []error
	refreshed := map[string]bool{}
	for _, a := range r.Agents.With[agents.MachineRefresher]() {
		refreshed[a.Name()] = true
		if path, ok, err := a.RefreshMachine(); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", a.Name(), err))
		} else if ok {
			changed = append(changed, path)
		}
	}
	for _, a := range r.Agents.With[agents.UserHooks]() {
		if refreshed[a.Name()] || !r.Agents.IsSupported(a.Name()) {
			continue
		}
		if path, ok, err := refreshUserHooks(a); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", a.Name(), err))
		} else if ok {
			changed = append(changed, path)
		}
	}
	return changed, errors.Join(errs...)
}

func refreshUserHooks(a agents.UserHooks) (string, bool, error) {
	path, err := a.UserHooksPath()
	if err != nil || path == "" {
		return "", false, err
	}
	data, err := hookmgr.ReadFile(path)
	if err != nil || data == nil {
		return path, false, err
	}
	termas := hookmgr.TermaPaths(data)
	if len(termas) != 1 {
		return path, false, nil
	}
	dir := filepath.Dir(path)
	cmd := hookmgr.UserHookCommand(termas[0])
	plan, err := a.PlanUserHooks(dir, cmd, true)
	if err != nil {
		return path, false, err
	}
	changed := false
	if !plan.Empty() {
		if err := hookmgr.ApplyThroughLinks(dir, plan); err != nil {
			return path, false, err
		}
		changed = true
	}
	if t, ok := a.(agents.HookTrusting); ok {
		done, err := t.SyncHookTrust(path, cmd)
		if err != nil {
			return path, changed, err
		}
		if done.Approved > 0 || done.Withdrawn > 0 {
			changed = true
		}
	}
	return path, changed, nil
}

func (r Refresher) Run(ctx context.Context) ([]string, error) {
	changed, err := r.machine(ctx)
	if err == nil {
		err = selfupdate.SaveRefreshed(r.StateDir, r.Version)
	}
	return changed, err
}

type Upgrade struct {
	Due     bool
	Changed []string
}

func (r Refresher) AfterUpgrade(ctx context.Context) (Upgrade, error) {
	if !selfupdate.NeedsRefresh(r.StateDir, r.Version) {
		return Upgrade{}, nil
	}
	up := Upgrade{Due: true}
	changed, err := r.machine(ctx)
	up.Changed = changed
	if err == nil {
		_ = selfupdate.SaveRefreshed(r.StateDir, r.Version)
	}
	return up, err
}
