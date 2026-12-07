package grok

import (
	"context"
	"os/exec"
	"slices"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/harness"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
)

const (
	name        = "grok"
	displayName = "Grok Build"

	hookEventEnv = "GROK_HOOK_EVENT"
)

const (
	eventSessionStart     = "grok-session-start"
	eventUserPromptSubmit = "grok-user-prompt-submit"
	eventPostToolUse      = "grok-post-tool-use"
	eventSubagentStart    = "grok-subagent-start"
	eventStop             = "grok-stop"
	eventSessionEnd       = "grok-session-end"
)

type Agent struct {
	ConfigDir string
}

func (Agent) Name() string { return name }

func (Agent) DisplayName() string { return displayName }

func (Agent) Present() bool {
	_, err := exec.LookPath("grok")
	return err == nil
}

func (Agent) Installed(ctx context.Context) bool {
	if _, old := tooOld(ctx); old {
		return false
	}
	return exporter{}.Detect(ctx).Found
}

func (Agent) DetectedVersion(ctx context.Context) string { return exporter{}.Detect(ctx).Version }

func (a Agent) Surfaces() []agents.Surface {
	return []agents.Surface{{Name: name, DisplayName: displayName + " (beta)", Installed: a.Installed}}
}

func (Agent) Events() map[string]agents.Handler {
	return map[string]agents.Handler{
		eventSessionStart:     sessionStart,
		eventUserPromptSubmit: userPromptSubmit,
		eventPostToolUse:      postToolUse,
		eventSubagentStart:    subagentStart,
		eventStop:             stop,
		eventSessionEnd:       sessionEnd,
	}
}

func (Agent) FlushAfter() []string { return []string{eventStop, eventSessionEnd} }

func (Agent) StartedHook(getenv func(string) string) bool { return getenv(hookEventEnv) != "" }

func (a Agent) Harness() harness.Harness { return exporter{dir: a.ConfigDir} }

func (Agent) Coverage() (attribution, telemetry agents.CapabilitySupport) {
	return agents.CapabilitySupport{Level: agents.SupportPartial, Note: "files its search_replace tool edits; a file a shell command or the write tool writes is not recorded"},
		agents.CapabilitySupport{Level: agents.SupportFull, Note: "model calls with tokens and grok's own cost, replies, tool calls and compaction ride grok's native OTLP logs to the local relay; terma's hooks report sessions, prompts, the session's title, subagent parents and edits. A sandboxed session is not collected"}
}

func (Agent) StateDirs() []string { return []string{subagentDir, titleDir, liveSkillsDir} }

func (Agent) ContentConsented(c hookrun.Consent) bool {
	return c.Global || slices.Contains(c.Agents, name)
}

var (
	_ agents.Agent           = Agent{}
	_ agents.Present         = Agent{}
	_ agents.Covered         = Agent{}
	_ agents.Exporting       = Agent{}
	_ agents.Surfaced        = Agent{}
	_ agents.UserHooks       = Agent{}
	_ agents.StaticUserHooks = Agent{}
	_ agents.HookStarter     = Agent{}
	_ agents.ContentConsent  = Agent{}
	_ agents.VersionReporter = Agent{}
	_ agents.StateKeeper     = Agent{}
)
