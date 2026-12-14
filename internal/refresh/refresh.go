package refresh

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/flock"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookmgr"
	"github.com/miradorlabs/terma-cli/internal/selfupdate"
)

type Refresher struct {
	ConfigDir    string
	StateDir     string
	Getenv       func(string) string
	Agents       *agents.Registry
	Version      string
	RelayService func(ctx context.Context) (path string, changed bool, err error)
	Migrate      func(ctx context.Context) (wrote []string, err error)
	Ready        func() bool
}

func (r Refresher) machine(ctx context.Context) ([]string, []*config.ReadOnlyError, error) {
	changed, readOnly, err := r.Machine()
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
	return changed, readOnly, err
}

func (r Refresher) Machine() (changed []string, readOnly []*config.ReadOnlyError, _ error) {
	var errs []error
	note := func(name, path string, ok bool, err error) {
		if ok && path != "" {
			changed = append(changed, path)
		}
		if err == nil {
			return
		}
		if ros, isRO := config.ReadOnlyErrors(err); isRO {
			readOnly = append(readOnly, ros...)
			return
		}
		errs = append(errs, fmt.Errorf("%s: %w", name, err))
	}
	refreshed := map[string]bool{}
	for _, a := range r.Agents.With[agents.MachineRefresher]() {
		refreshed[a.Name()] = true
		path, ok, err := a.RefreshMachine()
		note(a.Name(), path, ok, err)
	}
	for _, a := range r.Agents.With[agents.UserHooks]() {
		if refreshed[a.Name()] || !r.Agents.IsSupported(a.Name()) {
			continue
		}
		path, ok, err := r.refreshUserHooks(a)
		note(a.Name(), path, ok, err)
	}
	return changed, readOnly, errors.Join(errs...)
}

func (r Refresher) refreshUserHooks(a agents.UserHooks) (string, bool, error) {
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
	env := hookmgr.PreservedHookEnv(hookmgr.TermaHookEnv(data), hookmgr.HookEnv(r.ConfigDir, r.StateDir, r.Getenv))
	cmd := agents.HookCommand(a, termas[0], env)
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
		done, err := t.SyncHookTrust(path, cmd, agents.TrustRefresh)
		if err != nil {
			return path, changed, err
		}
		if done.Approved > 0 || done.Withdrawn > 0 {
			changed = true
		}
	}
	return path, changed, nil
}

type Result struct {
	Changed  []string
	ReadOnly []*config.ReadOnlyError
}

var ErrTornDown = errors.New("terma was torn down while the refresh waited")

func (r Refresher) Run(ctx context.Context) (Result, error) {
	unlock, err := selfupdate.LockRefresh(ctx, r.StateDir, true)
	if err != nil {
		return Result{}, err
	}
	defer unlock()
	if !r.ready() {
		return Result{}, ErrTornDown
	}
	changed, readOnly, err := r.machine(ctx)
	res := Result{Changed: changed, ReadOnly: readOnly}
	if err != nil {
		return res, err
	}
	return res, selfupdate.SaveRefreshed(r.StateDir, r.Version)
}

type Upgrade struct {
	Due      bool
	Changed  []string
	ReadOnly []*config.ReadOnlyError
}

func (r Refresher) AfterUpgrade(ctx context.Context) (Upgrade, error) {
	return r.afterUpgrade(ctx, true)
}

func (r Refresher) PostUpdate(ctx context.Context) (Upgrade, error) {
	return r.afterUpgrade(ctx, false)
}

func (r Refresher) afterUpgrade(ctx context.Context, settleReadOnly bool) (Upgrade, error) {
	unlock, due, err := r.due(ctx)
	if !due {
		return Upgrade{}, nil
	}
	if err != nil {
		return Upgrade{Due: true}, err
	}
	defer unlock()
	changed, readOnly, err := r.machine(ctx)
	up := Upgrade{Due: true, Changed: changed, ReadOnly: readOnly}
	if err != nil || len(readOnly) > 0 && !settleReadOnly {
		return up, err
	}
	return up, selfupdate.SaveRefreshed(r.StateDir, r.Version)
}

func (r Refresher) Hooks(ctx context.Context) (Result, error) {
	unlock, due, err := r.due(ctx)
	if !due || err != nil {
		return Result{}, err
	}
	defer unlock()
	changed, readOnly, err := r.Machine()
	return Result{Changed: changed, ReadOnly: readOnly}, err
}

func (r Refresher) due(ctx context.Context) (unlock func(), due bool, err error) {
	if !selfupdate.NeedsRefresh(r.StateDir, r.Version) {
		return nil, false, nil
	}
	unlock, err = selfupdate.LockRefresh(ctx, r.StateDir, false)
	if flock.IsBusy(err) {
		return nil, false, nil
	}
	if err != nil {
		return nil, true, err
	}
	if !selfupdate.NeedsRefresh(r.StateDir, r.Version) || !r.ready() {
		unlock()
		return nil, false, nil
	}
	return unlock, true, nil
}

func (r Refresher) ready() bool {
	return r.Ready == nil || r.Ready()
}
