package globalmode

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookmgr"
)

func (m Machine) TrustSteps(selected []string) ([]string, error) {
	var steps []string
	var errs []error
	for _, name := range m.userHookAgents(selected) {
		a, ok := m.Agents.Find[agents.UserHooksTrust](name)
		if !ok || m.ManagedDeployed(name) {
			continue
		}
		present, trusted, err := a.UserHooksTrusted()
		if err == nil && !present {
			err = fmt.Errorf("no Terma hooks are installed for %s", name)
		}
		if err != nil {
			errs = append(errs, err)
		} else if !trusted {
			steps = append(steps, a.UserHooksTrustStep())
		}
	}
	return steps, errors.Join(errs...)
}

func (m Machine) userHookAgents(selected []string) []string {
	var out []string
	for _, a := range m.Agents.With[agents.UserHooks]() {
		for _, choice := range agents.Selections(a) {
			if slices.Contains(selected, choice) {
				out = append(out, a.Name())
				break
			}
		}
	}
	return out
}

func (m Machine) syncUserHookTrust(selected []string, install bool, approved, then func(string)) ([]ReadOnlyHook, error) {
	terma, err := m.Terma()
	if err != nil {
		return nil, nil
	}
	covered := m.userHookAgents(selected)
	var ro []ReadOnlyHook
	for _, a := range m.Agents.With[agents.UserHooks]() {
		t, ok := a.(agents.HookTrusting)
		if !ok || m.Only && !slices.Contains(covered, a.Name()) {
			continue
		}
		path, err := a.UserHooksPath()
		if err != nil {
			continue
		}
		mode := agents.TrustWithdraw
		if install && slices.Contains(covered, a.Name()) && !m.ManagedDeployed(a.Name()) {
			mode = agents.TrustInstall
		}
		done, err := t.SyncHookTrust(path, hookmgr.UserHookCommand(terma), mode)
		if errors.Is(err, config.ErrStateWrite) {
			return ro, err
		}
		if ros, ok := config.ReadOnlyErrors(err); ok {
			ro = append(ro, readOnlyHooks(a, ros, mode == agents.TrustWithdraw)...)
			continue
		}
		switch {
		case err != nil:
			then("Terma could not approve its " + a.DisplayName() + " hooks itself (" + err.Error() + ").")
		case done.Approved > 0:
			approved(fmt.Sprintf("%s: approved Terma's %d machine-wide hooks (review them with /hooks)", a.DisplayName(), done.Approved))
		}
	}
	return ro, nil
}

type ReadOnlyHook struct {
	Display, Path string
	Agent         agents.Agent
	Removing      bool
	Err           *config.ReadOnlyError
}

func readOnlyHooks(a agents.Agent, ros []*config.ReadOnlyError, removing bool) []ReadOnlyHook {
	out := make([]ReadOnlyHook, 0, len(ros))
	for _, r := range ros {
		out = append(out, ReadOnlyHook{Display: a.DisplayName(), Path: r.Path, Agent: a, Removing: removing, Err: r})
	}
	return out
}

func (m Machine) ApplyUserHooks(selected []string, install bool) ([]string, error) {
	changed, _, ro, err := m.applyUserHooks(selected, install)
	for _, r := range ro {
		err = errors.Join(err, r.Err)
	}
	return changed, err
}

func (m Machine) applyUserHooks(selected []string, install bool) (changed, notes []string, ro []ReadOnlyHook, _ error) {
	terma, err := m.Terma()
	if err != nil {
		return nil, nil, nil, err
	}
	covered := m.userHookAgents(selected)
	for _, a := range m.Agents.With[agents.UserHooks]() {
		if !m.Agents.IsSelectable(a.Name()) || m.Only && !slices.Contains(covered, a.Name()) {
			continue
		}
		want := install && slices.Contains(covered, a.Name()) && !m.ManagedDeployed(a.Name())
		paths, err := agents.UserHooksPaths(a)
		if err != nil {
			return changed, notes, ro, err
		}
		for _, path := range paths {
			done, err := m.applyAgentHooks(a, path, terma, want, &notes)
			if ros, ok := config.ReadOnlyErrors(err); ok {
				ro = append(ro, readOnlyHooks(a, ros, !want)...)
				continue
			}
			if err != nil {
				return changed, notes, ro, err
			}
			if done {
				changed = append(changed, path)
			}
		}
	}
	return changed, notes, ro, nil
}

func (m Machine) applyAgentHooks(a agents.UserHooks, path, terma string, want bool, notes *[]string) (bool, error) {
	dir := filepath.Dir(path)
	if !want {
		if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
	}
	plan, err := a.PlanUserHooks(dir, agents.HookCommand(a, terma, m.hookEnv()), want)
	if err != nil {
		return false, err
	}
	for _, note := range plan.Notes {
		*notes = append(*notes, a.DisplayName()+": "+note)
	}
	if plan.Empty() {
		return false, nil
	}
	if want {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return false, config.WrapReadOnly(path, err)
		}
	}
	if err := hookmgr.ApplyThroughLinks(dir, plan); err != nil {
		return false, err
	}
	return true, nil
}

func (m Machine) managedHookFiles(agent string) []string {
	if m.ManagedRoot == "" {
		return nil
	}
	a, ok := m.Agents.Lookup(agent)
	if !ok {
		return nil
	}
	managed, ok := a.(agents.ManagedHooks)
	if !ok {
		return nil
	}
	return managed.ManagedHookFiles(m.ManagedRoot)
}

func (m Machine) ManagedDeployed(agent string) bool {
	return hookmgr.InspectManagedHookFiles(m.managedHookFiles(agent)) == hookmgr.ManagedHooksActive
}

func (m Machine) hookEnv() map[string]string {
	return hookmgr.HookEnv(m.ConfigDir, m.StateDir, m.Getenv)
}
