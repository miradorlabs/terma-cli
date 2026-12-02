//go:build unix

package globalmode

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/agentstest"
	"github.com/miradorlabs/terma-cli/internal/config"
)

func TestReadOnlyHooksFileIsReportedAndTheRestWritten(t *testing.T) {
	m, hooks := sandbox(t)
	locked := filepath.Join(t.TempDir(), "hooks.json")
	if err := os.WriteFile(locked, []byte("{}\n"), 0o444); err != nil {
		t.Fatal(err)
	}
	fake := agentstest.UserHooked{Agent: agentstest.Agent{ID: "fake", Label: "fake-cli"}, Path: hooks, Others: []string{locked}}
	m.Agents = agents.New(fake).Support(fake)
	ro, err := m.Apply([]string{"fake"}, func(string) {}, func(string) {}, func(string) {})
	if err != nil || len(ro) != 1 || ro[0].Path != locked || ro[0].Agent != "fake" {
		t.Fatalf("Apply = %+v, %v; want the read-only file reported", ro, err)
	}
	if data, _ := os.ReadFile(hooks); !strings.Contains(string(data), "hook --user fake-stop") {
		t.Fatalf("the writable hooks file was not written:\n%s", data)
	}
	if data, _ := os.ReadFile(locked); string(data) != "{}\n" {
		t.Fatalf("the read-only hooks file changed:\n%s", data)
	}
	ro, err = m.Remove(func(string) {})
	if err != nil || len(ro) != 0 {
		t.Fatalf("Remove = %+v, %v", ro, err)
	}
}

type trusting struct {
	agentstest.UserHooked
	modes *[]agents.HookTrustMode
	err   error
}

func (a trusting) SyncHookTrust(string, func(string) string, agents.HookTrustMode) (agents.TrustSync, error) {
	return agents.TrustSync{}, a.err
}

type recording struct{ trusting }

func (a recording) SyncHookTrust(_ string, _ func(string) string, mode agents.HookTrustMode) (agents.TrustSync, error) {
	*a.modes = append(*a.modes, mode)
	return agents.TrustSync{}, a.err
}

func TestHookTrustIsWithdrawnWheneverHooksAreNotWanted(t *testing.T) {
	m, hooks := sandbox(t)
	var modes []agents.HookTrustMode
	fake := recording{trusting{UserHooked: agentstest.UserHooked{Agent: agentstest.Agent{ID: "fake", Label: "fake-cli"}, Path: hooks}, modes: &modes}}
	m.Agents = agents.New(fake).Support(fake)
	nop := func(string) {}
	if _, err := m.Apply([]string{"fake"}, nop, nop, nop); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Apply([]string{"other"}, nop, nop, nop); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Remove(nop); err != nil {
		t.Fatal(err)
	}
	if want := []agents.HookTrustMode{agents.TrustInstall, agents.TrustWithdraw, agents.TrustWithdraw}; !slices.Equal(modes, want) {
		t.Fatalf("modes %v, want %v", modes, want)
	}
}

func TestOnlyATrustStateWriteFailureStopsSetup(t *testing.T) {
	m, hooks := sandbox(t)
	nop := func(string) {}
	for _, tc := range []struct {
		err      error
		failing  bool
		readOnly bool
	}{
		{err: fmt.Errorf("%w: disk full", config.ErrStateWrite), failing: true},
		{err: &config.ReadOnlyError{Path: "/codex/config.toml", Err: os.ErrPermission}, readOnly: true},
		{err: errors.New("parse config.toml: bad")},
	} {
		var said []string
		fake := trusting{UserHooked: agentstest.UserHooked{Agent: agentstest.Agent{ID: "fake", Label: "fake-cli"}, Path: hooks}, err: tc.err}
		m.Agents = agents.New(fake).Support(fake)
		ro, err := m.Apply([]string{"fake"}, nop, nop, func(s string) { said = append(said, s) })
		if (err != nil) != tc.failing || (len(ro) == 1) != tc.readOnly {
			t.Errorf("%v: Apply = %+v, %v", tc.err, ro, err)
		}
		if !tc.failing && !tc.readOnly && !slices.ContainsFunc(said, func(s string) bool { return strings.Contains(s, "could not approve") }) {
			t.Errorf("%v: no note, said %q", tc.err, said)
		}
	}
}
