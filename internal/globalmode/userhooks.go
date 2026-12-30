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
	"github.com/miradorlabs/terma-cli/internal/harness"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookmgr"
)

// `terma setup` writes machine-wide hooks into each agent's user-level hooks file.

// TrustSteps are what the developer must do before machine-wide hooks run: one per agent
// that does not yet run all of terma's entries as written. A file setup left unchanged can
// still be one, trusted before an earlier setup rewrote it.
func (m Machine) TrustSteps(selected []string) []string {
	var steps []string
	for _, name := range m.userHookAgents(selected) {
		a, ok := m.Agents.Find[agents.UserHooksTrust](name)
		if !ok || m.ManagedDeployed(name) {
			continue
		}
		// Unreadable trust is not trusted: the step is the way to find out.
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

// syncUserHookTrust keeps each agent's approvals of terma's machine-wide entries in step
// with the hooks file as ApplyUserHooks left it: approved while there, withdrawn once gone.
// A failure leaves TrustSteps to say what the developer does instead.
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

// ApplyUserHooks writes terma's entries into each covered agent's machine-wide hooks file,
// or removes them. One that fails keeps no other from being changed.
func (m Machine) ApplyUserHooks(selected []string, install bool) ([]string, error) {
	terma, err := m.Terma()
	if err != nil {
		return nil, err
	}
	covered := m.userHookAgents(selected)
	var changed []string
	var errs []error
	for _, a := range m.Agents.With[agents.UserHooks]() {
		// Not where the organization's managed hooks run: both would fire.
		want := install && slices.Contains(covered, a.Name()) && !m.ManagedDeployed(a.Name())
		path, err := a.UserHooksPath()
		dir, file := filepath.Dir(path), filepath.Base(path)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if !want {
			if _, err := os.Stat(filepath.Join(dir, file)); errors.Is(err, fs.ErrNotExist) {
				continue
			}
		}
		plan, err := a.PlanUserHooks(dir, hookmgr.UserHookCommand(terma), want)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if plan.Empty() {
			continue
		}
		if want {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				errs = append(errs, err)
				continue
			}
		}
		// Often a dotfiles link: written through, as the exporter step does.
		if err := hookmgr.ApplyThroughLinks(dir, plan); err != nil {
			errs = append(errs, err)
			continue
		}
		changed = append(changed, filepath.Join(dir, file))
	}
	return changed, errors.Join(errs...)
}

// OtherHooks is an agent's machine-wide hooks file whose hooks run another terma.
type OtherHooks struct {
	Agent agents.UserHooks
	Path  string
	Terma string
}

// HookFiles sorts the agents' machine-wide hooks files that hold terma's hooks by the terma they
// run: ours run this one, theirs another that is still there.
func (m Machine) HookFiles() (ours []string, theirs []OtherHooks) {
	terma, err := m.Terma()
	if err != nil {
		return nil, nil
	}
	for _, a := range m.Agents.With[agents.UserHooks]() {
		path, err := a.UserHooksPath()
		if err != nil {
			continue
		}
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		for _, exe := range hookmgr.HookExecutables(data) {
			if harness.SameFile(exe, terma) {
				ours = append(ours, path)
				break
			}
			if _, err := os.Stat(exe); err == nil {
				theirs = append(theirs, OtherHooks{Agent: a, Path: path, Terma: exe})
				break
			}
		}
	}
	return ours, theirs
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

// ManagedDeployed reports whether the organization's managed hooks run agent's sessions
// here.
func (m Machine) ManagedDeployed(agent string) bool {
	for _, f := range m.managedHookFiles(agent) {
		if data, err := os.ReadFile(f); err == nil && strings.Contains(string(data), " hook --user ") {
			return true
		}
	}
	return false
}
