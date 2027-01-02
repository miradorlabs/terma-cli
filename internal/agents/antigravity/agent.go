package antigravity

import (
	"context"
	"encoding/json"
	"os/exec"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
)

type Agent struct{ ConfigDir string }

func (Agent) Name() string        { return "antigravity" }
func (Agent) DisplayName() string { return "Antigravity" }

func (a Agent) Surfaces() []agents.Surface {
	need, _ := requiredVersion()
	return []agents.Surface{{Name: a.Name(), DisplayName: a.DisplayName() + " " + need + "+ (beta)", Installed: a.Installed}}
}

func (Agent) Present() bool {
	if _, err := exec.LookPath("agy"); err == nil {
		return true
	}
	clients, _ := clientHomes()
	return len(clients) > 0
}

func (Agent) Installed(ctx context.Context) bool {
	if _, old := tooOld(ctx); !old && detect(ctx).Found {
		return true
	}
	clients, _ := clientHomes()
	return len(clients) > 0
}

func (Agent) DetectedVersion(ctx context.Context) string { return detect(ctx).Version }

func (Agent) Events() map[string]agents.Handler {
	return map[string]agents.Handler{
		"antigravity-pre-invocation":  preInvocation,
		"antigravity-post-tool-use":   postToolUse,
		"antigravity-post-invocation": postInvocation,
		"antigravity-stop":            stop,
	}
}

func (Agent) FlushAfter() []string { return []string{"antigravity-stop"} }

func (a Agent) WhenHooksOff() map[string]agents.Handler {
	off := map[string]agents.Handler{}
	for event := range a.Events() {
		off[event] = func(_ context.Context, env hookrun.Env) error {
			antigravityAck(env)
			endAntigravityTurnInEnvironment(env)
			return nil
		}
	}
	return off
}

func (Agent) Renders() map[string]agents.RenderHandler {
	return map[string]agents.RenderHandler{antigravityStatusLineEvent: func(ctx context.Context, env hookrun.Env) int {
		renderer, err := statusLineRenderer(env.RecordsDir())
		if err != nil {
			env.Logf("status line record: %v", err)
		}
		return antigravityStatusLine(ctx, env, renderer, "")
	}}
}

func (Agent) PayloadSession(payload []byte) (hookrun.PayloadSession, bool) {
	var in antigravityHookInput
	if json.Unmarshal(payload, &in) != nil || in.id() == "" {
		return hookrun.PayloadSession{}, false
	}
	return hookrun.PayloadSession{ID: in.id(), Cwd: in.cwd("")}, true
}

func (Agent) Coverage() (attribution, telemetry agents.CapabilitySupport) {
	return agents.CapabilitySupport{Level: agents.SupportPartial, Note: "files its file tools write; a file a shell command writes is not recorded"},
		agents.CapabilitySupport{Level: agents.SupportPartial, Note: "hooks and its transcript, no OTLP export: each model call's tokens (thinking not counted apart), every turn and tool step; under the project's content policy, each prompt, reply, tool call's arguments and tool's result, cut at 16 KiB, and the session's title; no thinking; plan, quota and account from the status line, interactive agy sessions only, so none from T3 Code threads; the version of the running agy or of T3 Code's own copy, none when terma cannot tell or on Windows; no cost or tool durations"}
}

func (Agent) ContentConsented(c hookrun.Consent) bool { return contentConsented(c) }

var (
	_ agents.Covered              = Agent{}
	_ agents.StateKeeper          = Agent{}
	_ agents.Agent                = Agent{}
	_ agents.Present              = Agent{}
	_ agents.PayloadReader        = Agent{}
	_ agents.UserHooks            = Agent{}
	_ agents.StaticUserHooks      = Agent{}
	_ agents.StaticUserHooksFiles = Agent{}
	_ agents.UserHooksFiles       = Agent{}
	_ agents.Surfaced             = Agent{}
	_ agents.OffSwitched          = Agent{}
	_ agents.VersionReporter      = Agent{}
	_ agents.MachineRefresher     = Agent{}
	_ agents.StatusLiner          = Agent{}
	_ agents.Renderer             = Agent{}
	_ agents.ContentConsent       = Agent{}
)

func (Agent) StateDirs() []string {
	return []string{antigravityObservationDir, antigravityTurnDir, antigravityCallDir, antigravityStatusLineDir, antigravityVersionDir, antigravityTitleDir}
}
