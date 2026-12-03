package agents

import (
	"context"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookmgr"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
)

type UserHooks interface {
	Agent
	UserHooksPath() (string, error)
	PlanUserHooks(dir string, command func(string) string, install bool) (hookmgr.Plan, error)
}

type UserHooksFiles interface {
	UserHooksPaths() ([]string, error)
}

func UserHooksPaths(a UserHooks) ([]string, error) {
	if f, ok := a.(UserHooksFiles); ok {
		return f.UserHooksPaths()
	}
	path, err := a.UserHooksPath()
	if err != nil {
		return nil, err
	}
	return []string{path}, nil
}

type UserHooksTrust interface {
	UserHooksTrustStep() string
	UserHooksTrusted() (present, trusted bool, err error)
}

type HookTrustMode int

const (
	TrustInstall HookTrustMode = iota
	TrustWithdraw
	TrustRefresh
)

type HookTrusting interface {
	SyncHookTrust(hooksFile string, command func(event string) string, mode HookTrustMode) (TrustSync, error)
}

type TrustSync struct{ Approved, Withdrawn int }

type ManagedHooks interface {
	Agent
	ManagedHookFiles(root string) []string
	ManagedConfig(command func(event string) string) (name string, data []byte, err error)

	ManagedDeploy() string
}

type PayloadReader interface {
	PayloadSession(payload []byte) (hookrun.PayloadSession, bool)
}

type HookStarter interface {
	StartedHook(getenv func(string) string) bool
}

type RenderHandler = func(context.Context, hookrun.Env) int

type Renderer interface {
	Renders() map[string]RenderHandler
}

type OffSwitched interface {
	WhenHooksOff() map[string]Handler
}

type VersionReporter interface {
	DetectedVersion(ctx context.Context) string
}
