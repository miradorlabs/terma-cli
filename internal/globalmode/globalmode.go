package globalmode

import (
	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/ui/output"
)

type Machine struct {
	ConfigDir   string
	StateDir    string
	Getenv      func(string) string
	Agents      *agents.Registry
	Terma       func() (string, error)
	ManagedRoot string
	CoachGuide  func()
	Only        bool
}

func (m Machine) Apply(selected []string, said, approved, then func(string)) ([]ReadOnlyHook, error) {
	return m.apply(selected, true, said, approved, then)
}

func (m Machine) Remove(said func(string)) ([]ReadOnlyHook, error) {
	return m.apply(nil, false, said, said, func(string) {})
}

func (m Machine) apply(selected []string, install bool, said, approved, then func(string)) ([]ReadOnlyHook, error) {
	files, notes, ro, err := m.applyUserHooks(selected, install)
	if err != nil {
		return ro, err
	}
	for _, f := range files {
		said("Machine-wide hooks updated: " + output.TildePath(f))
	}
	for _, note := range notes {
		said(note)
	}
	trustRO, err := m.syncUserHookTrust(selected, install, approved, then)
	ro = append(ro, trustRO...)
	if err != nil {
		return ro, err
	}
	steps, _ := m.TrustSteps(selected)
	for _, step := range steps {
		then(step)
	}
	if install {
		m.syncCoach()
	}
	return ro, nil
}
