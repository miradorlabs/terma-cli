package agentstest

import (
	"cmp"
	"context"
	"path/filepath"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookmgr"
)

type Agent struct {
	ID, Label string
}

func (a Agent) Name() string { return a.ID }

func (a Agent) DisplayName() string { return a.ID }

func (Agent) Present() bool { return true }

func (Agent) Installed(context.Context) bool { return true }

func (Agent) Events() map[string]agents.Handler { return nil }

func (Agent) FlushAfter() []string { return nil }

func (a Agent) Tool() string { return cmp.Or(a.Label, a.ID) }

type UserHooked struct {
	Agent
	Path    string
	Others  []string
	LeftOut string
}

func (u UserHooked) UserHooksPath() (string, error) { return u.Path, nil }

func (u UserHooked) UserHooksPaths() ([]string, error) {
	return append([]string{u.Path}, u.Others...), nil
}

func (u UserHooked) PlanUserHooks(dir string, command func(string) string, install bool) (hookmgr.Plan, error) {
	if install && u.LeftOut != "" {
		return hookmgr.Plan{Notes: []string{u.LeftOut}}, nil
	}
	g, err := hookmgr.Group("Stop", "", map[string]string{"type": "command", "command": command(u.ID + "-stop")})
	if err != nil {
		return hookmgr.Plan{}, err
	}
	return hookmgr.MergeEventHooks(dir, hookmgr.HooksFile{Path: filepath.Base(u.Path)}, []hookmgr.EventHook{g}, install)
}

type Refreshing struct {
	Agent
	Path    string
	Err     error
	Changed bool
}

func (r Refreshing) RefreshMachine() (string, bool, error) {
	return r.Path, r.Path != "" && (r.Err == nil || r.Changed), r.Err
}

var (
	_ agents.MachineRefresher = Refreshing{}
	_ agents.Agent            = Agent{}
	_ agents.Labeled          = Agent{}
	_ agents.UserHooks        = UserHooked{}
	_ agents.UserHooksFiles   = UserHooked{}
)

type CleanHooked struct{ UserHooked }

func (CleanHooked) HooksRunInCleanEnv() {}
