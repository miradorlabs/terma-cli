package globalmode

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookmgr"
)

func (m Machine) TrustSteps(selected []string) []string {
	var steps []string
	for _, name := range m.userHookAgents(selected) {
		a, ok := m.Agents.Find[agents.UserHooksTrust](name)
		if !ok || m.ManagedDeployed(name) {
			continue
		}
		if present, trusted, err := a.UserHooksTrusted(); err != nil || present && !trusted {
			steps = append(steps, a.UserHooksTrustStep())
		}
	}
	return steps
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

func (m Machine) syncUserHookTrust(approved, then func(string)) {
	terma, err := m.Terma()
	if err != nil {
		return
	}
	for _, a := range m.Agents.With[agents.UserHooks]() {
		t, ok := a.(agents.HookTrusting)
		if !ok {
			continue
		}
		path, err := a.UserHooksPath()
		if err != nil {
			continue
		}
		done, err := t.SyncHookTrust(path, hookmgr.UserHookCommand(terma))
		switch {
		case err != nil:
			then("Terma could not approve its " + a.DisplayName() + " hooks itself (" + err.Error() + ").")
		case done.Approved > 0:
			approved(fmt.Sprintf("%s: approved Terma's %d machine-wide hooks (review them with /hooks)", a.DisplayName(), done.Approved))
		}
	}
}

func (m Machine) ApplyUserHooks(selected []string, install bool) ([]string, error) {
	changed, _, err := m.applyUserHooks(selected, install)
	return changed, err
}

func (m Machine) applyUserHooks(selected []string, install bool) (changed, notes []string, _ error) {
	terma, err := m.Terma()
	if err != nil {
		return nil, nil, err
	}
	covered := m.userHookAgents(selected)
	for _, a := range m.Agents.With[agents.UserHooks]() {
		if !m.Agents.IsSupported(a.Name()) {
			continue
		}
		want := install && slices.Contains(covered, a.Name()) && !m.ManagedDeployed(a.Name())
		paths, err := agents.UserHooksPaths(a)
		if err != nil {
			return changed, notes, err
		}
		for _, path := range paths {
			done, err := m.applyAgentHooks(a, path, terma, want, &notes)
			if err != nil {
				return changed, notes, err
			}
			if done {
				changed = append(changed, path)
			}
		}
	}
	return changed, notes, nil
}

func (m Machine) applyAgentHooks(a agents.UserHooks, path, terma string, want bool, notes *[]string) (bool, error) {
	dir := filepath.Dir(path)
	if !want {
		if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
	}
	plan, err := a.PlanUserHooks(dir, hookmgr.UserHookCommand(terma), want)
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
			return false, err
		}
	}
	if err := hookmgr.ApplyThroughLinks(dir, plan); err != nil {
		return false, err
	}
	return true, nil
}

func (m Machine) managedHookFiles(agent string) []string {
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
	for _, f := range m.managedHookFiles(agent) {
		if data, err := os.ReadFile(f); err == nil && strings.Contains(string(data), " hook --user ") {
			return true
		}
	}
	return false
}
