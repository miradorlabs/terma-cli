package claude

import (
	"context"
	"path/filepath"
	"runtime"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/harness"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookmgr"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
)

const (
	name        = "claude"
	displayName = "Claude Code"
)

type Agent struct {
	ConfigDir string
}

func (Agent) Name() string { return name }

func (Agent) DisplayName() string { return displayName }

func (Agent) Installed(ctx context.Context) bool { return exporter{}.Detect(ctx).Found }

func (Agent) Events() map[string]agents.Handler {
	return map[string]agents.Handler{
		"session-start":         sessionStart,
		"session-end":           sessionEnd,
		"pre-tool-use":          preToolUse,
		"post-tool-use":         postToolUse,
		"post-tool-use-failure": postToolUseFailure,
		"post-tool-batch":       postToolBatch,
		"interrupt":             interrupt,
		"stop":                  stop,
		"stop-failure":          stopFailure,
		"user-prompt-submit":    userPromptSubmit,
		"subagent-start":        subagentStart,
		"subagent-stop":         subagentStop,
	}
}

func (Agent) FlushAfter() []string { return []string{"session-end", "stop", "stop-failure"} }

func (Agent) UserHooksPath() (string, error) { return (exporter{}).ConfigPath() }
func (Agent) PlanUserHooks(dir string, command func(string) string, install bool) (hookmgr.Plan, error) {
	return planUserHooks(dir, command, install)
}
func (Agent) ManagedHookFiles(root string) []string {
	if runtime.GOOS == "darwin" {
		return []string{filepath.Join(root, "Library", "Application Support", "ClaudeCode", "managed-settings.json")}
	}
	return []string{filepath.Join(root, "etc", "claude-code", "managed-settings.json")}
}

func (Agent) ManagedConfig(command func(string) string) (string, []byte, error) {
	data, err := managedSettings(command)
	return "claude-managed-settings.json", data, err
}

func (Agent) ManagedDeploy() string {
	return "macOS `/Library/Application Support/ClaudeCode/managed-settings.json`,\n  Linux `/etc/claude-code/managed-settings.json` (merge its `hooks` into a file you already deploy)."
}

func (a Agent) Harness() harness.Harness { return exporter{dir: a.ConfigDir} }

func (a Agent) RefreshMachine() (string, bool, error) {
	path, changed, err := exporter{dir: a.ConfigDir}.RefreshStatusLine()
	if err != nil || path == "" {
		return path, changed, err
	}
	hooks, err := refreshUserHooks(path)
	return path, changed || hooks, err
}

func (Agent) Renders() map[string]agents.RenderHandler {
	return map[string]agents.RenderHandler{"statusline": func(ctx context.Context, env hookrun.Env) int {
		renderer, err := statusLineRenderer(env.ConfigDir)
		if err != nil {
			env.Logf("status line record: %v", err)
		}
		return statusLine(ctx, env, statusLineOptions{Renderer: renderer, Indicator: env.Spool != nil, OnCapture: env.Flush})
	}}
}

func (Agent) Coverage() (attribution, telemetry agents.CapabilitySupport) {
	return agents.CapabilitySupport{Level: agents.SupportFull},
		agents.CapabilitySupport{Level: agents.SupportFull}
}

func (a Agent) InstallStatusLine() (bool, error) {
	return exporter{dir: a.ConfigDir}.InstallStatusLine()
}

func (a Agent) StatusLineState(cwd string) (agents.StatusLineState, error) {
	return exporter{dir: a.ConfigDir}.StatusLineState(cwd)
}

func (a Agent) RemoveStatusLine() (bool, error) { return exporter{dir: a.ConfigDir}.RemoveStatusLine() }

func (Agent) EmissionStatus(root string) (harness.Status, error) {
	return exporter{}.EmissionStatus(root)
}

func (Agent) TelemetrySwitch() string { return exporter{}.TelemetrySwitch() }

var (
	_ agents.StatusLiner      = Agent{}
	_ agents.StateKeeper      = Agent{}
	_ agents.ContentConsent   = Agent{}
	_ agents.EmissionChecker  = Agent{}
	_ agents.Covered          = Agent{}
	_ agents.Renderer         = Agent{}
	_ agents.MachineRefresher = Agent{}
	_ agents.Exporting        = Agent{}
	_ agents.Agent            = Agent{}
	_ agents.UserHooks        = Agent{}
	_ agents.ManagedHooks     = Agent{}
)

func (Agent) StateDirs() []string {
	return []string{claudeSubagentDir, statusLineStateDir, claudeTitleStateDir, claudeAccountStateDir, claudeLimitStateDir, claudeCallResponseStateDir}
}

func (Agent) ContentConsented(c hookrun.Consent) bool { return titleConsented(c) }
