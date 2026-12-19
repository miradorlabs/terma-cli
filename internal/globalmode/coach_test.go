package globalmode

import (
	"testing"

	"github.com/miradorlabs/terma-cli/internal/agents"
)

func TestCoachGuideSyncsOnlyOnInstall(t *testing.T) {
	calls := 0
	m := Machine{Agents: agents.New(), Terma: func() (string, error) { return "terma", nil }, CoachGuide: func() { calls++ }}
	quiet := func(s string) { t.Errorf("unexpected message %q", s) }
	if _, err := m.Apply(nil, quiet, quiet, quiet); err != nil || calls != 1 {
		t.Fatalf("install: %v, coach calls = %d", err, calls)
	}
	if _, err := m.Remove(quiet); err != nil || calls != 1 {
		t.Fatalf("remove: %v, coach calls = %d", err, calls)
	}
}
