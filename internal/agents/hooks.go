package agents

import (
	"context"
	"time"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookmgr"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
)

type UserHooks interface {
	Agent
	UserHooksPath() (string, error)
	PlanUserHooks(dir string, command func(string) string, install bool) (hookmgr.Plan, error)
}

type StaticUserHooks interface {
	UserHooks
	PlanUserHooksStatic(dir string, command func(string) string, install bool) (hookmgr.Plan, error)
}

func PlanUserHooksStatic(a UserHooks, dir string, command func(string) string, install bool) (hookmgr.Plan, error) {
	if s, ok := a.(StaticUserHooks); ok {
		return s.PlanUserHooksStatic(dir, command, install)
	}
	return a.PlanUserHooks(dir, command, install)
}

type HookPlugin interface {
	Agent
	HookPluginInstalled() bool
}

type StaticUserHooksFiles interface {
	StaticUserHooksPaths() ([]string, error)
}

func StaticUserHooksPaths(a UserHooks) ([]string, error) {
	if f, ok := a.(StaticUserHooksFiles); ok {
		return f.StaticUserHooksPaths()
	}
	return UserHooksPaths(a)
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

type CleanHookEnv interface {
	UserHooks
	HooksRunInCleanEnv()
}

func HookCommand(a Agent, terma string, env map[string]string) func(event string) string {
	if _, clean := a.(CleanHookEnv); clean {
		return hookmgr.UserHookCommandIn(terma, env)
	}
	return hookmgr.UserHookCommand(terma)
}

type EarlyDetacher interface {
	EarlyDetach(event string, getenv func(string) string) ([]string, bool)
}

type TimeoutProvider interface {
	TimeoutFor(event string) time.Duration
}

type UserHooksTrust interface {
	UserHooksTrustStep() string
	UserHooksTrusted() (present, trusted bool, err error)
	UserHooksAwaitApproval(command func(event string) string) (bool, error)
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

type CoachOnly interface {
	Agent
	CoachOnly()
}

type CoachLimited interface {
	Agent
	CoachUnsupported() string
}
