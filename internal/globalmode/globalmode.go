package globalmode

import (
	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/ui/output"
)

type Machine struct {
	ConfigDir   string
	Agents      *agents.Registry
	Terma       func() (string, error)
	ManagedRoot string
}

func (m Machine) Apply(selected []string, said, approved, then func(string)) error {
	return m.apply(selected, true, said, approved, then)
}

func (m Machine) Remove(said func(string)) error {
	return m.apply(nil, false, said, said, func(string) {})
}

func (m Machine) apply(selected []string, install bool, said, approved, then func(string)) error {
	files, notes, err := m.applyUserHooks(selected, install)
	if err != nil {
		return err
	}
	for _, f := range files {
		said("Machine-wide hooks updated: " + output.TildePath(f))
	}
	for _, note := range notes {
		said(note)
	}
	m.syncUserHookTrust(approved, then)
	for _, step := range m.TrustSteps(selected) {
		then(step)
	}
	return nil
}
