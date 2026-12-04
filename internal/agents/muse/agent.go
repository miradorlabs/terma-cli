package muse

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookmgr"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/session"
)

const displayName = "Muse Code"

type Agent struct{ ConfigDir string }

func (Agent) Name() string        { return museTool }
func (Agent) DisplayName() string { return displayName }

func (a Agent) Surfaces() []agents.Surface {
	return []agents.Surface{{Name: museTool, DisplayName: displayName + " " + minimumVersion + "+ (beta)", Installed: a.Installed}}
}

func (Agent) Present() bool {
	_, err := exec.LookPath("muse")
	return err == nil
}

func (Agent) Installed(ctx context.Context) bool {
	d := detect(ctx)
	return d.Found && !tooOld(d.Version)
}

func (Agent) DetectedVersion(ctx context.Context) string { return detect(ctx).Version }

func (Agent) Events() map[string]agents.Handler {
	return map[string]agents.Handler{
		eventSessionStart:  sweepHook,
		eventPostToolUse:   sweepHook,
		eventPostToolBatch: sweepHook,
		eventStop:          stop,
		eventSessionEnd:    sessionEnd,
		eventInterrupt:     interrupt,
		eventDrain:         drain,
	}
}

func (Agent) FlushAfter() []string { return []string{eventStop, eventInterrupt, eventDrain} }

func (Agent) PayloadSession([]byte) (hookrun.PayloadSession, bool) {
	return hookrun.PayloadSession{}, false
}

func (Agent) HooksRunInCleanEnv() {}

func (Agent) EarlyDetach(event string, getenv func(string) string) ([]string, bool) {
	if event != eventSessionEnd {
		return nil, false
	}
	if !session.ValidID(getenv(sessionEnv)) {
		return nil, true
	}
	return drainArgs(triggerSessionEnd, 0), true
}

func (Agent) TimeoutFor(event string) time.Duration {
	if event == eventDrain {
		return drainTimeout
	}
	return 0
}

func (Agent) UserHooksPath() (string, error) {
	dir, err := configDir(os.Getenv)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, settingsFile), nil
}

func (Agent) PlanUserHooks(dir string, command func(string) string, install bool) (hookmgr.Plan, error) {
	return planHooks(dir, command, install)
}

func (Agent) Coverage() (attribution, telemetry agents.CapabilitySupport) {
	return agents.CapabilitySupport{Level: agents.SupportPartial, Note: "files its write_file, edit_file and apply_patch tools write; a file a shell command writes is not recorded"},
		agents.CapabilitySupport{Level: agents.SupportPartial, Note: "hooks and its session log, no OTLP export: each model call's tokens, thinking included, every turn, tool call, subagent and reminder; under the project's content policy, each prompt, reply, tool call's arguments and tool's result, cut at 16 KiB; no thinking text, session title, cost, plan or quota"}
}

func (Agent) ContentConsented(c hookrun.Consent) bool { return contentConsented(c) }

func (Agent) StateDirs() []string { return []string{cursorDir} }

var (
	_ agents.Agent           = Agent{}
	_ agents.Present         = Agent{}
	_ agents.Covered         = Agent{}
	_ agents.Surfaced        = Agent{}
	_ agents.UserHooks       = Agent{}
	_ agents.CleanHookEnv    = Agent{}
	_ agents.EarlyDetacher   = Agent{}
	_ agents.TimeoutProvider = Agent{}
	_ agents.PayloadReader   = Agent{}
	_ agents.VersionReporter = Agent{}
	_ agents.StateKeeper     = Agent{}
	_ agents.ContentConsent  = Agent{}
	_ agents.Declarative     = Agent{}
	_ agents.HistorySource   = Agent{}
)

func (a Agent) DeclarativeConfig(req agents.DeclarativeRequest) (agents.DeclarativeConfig, error) {
	settings, err := renderHooks(hookmgr.UserHookCommand(req.Terma))
	if err != nil {
		return agents.DeclarativeConfig{}, err
	}
	return agents.DeclarativeConfig{
		Agent: a.Name(),
		Files: []agents.DeclarativeFile{{Target: "~/.config/muse/settings.json", Format: "json", Merge: true, Content: string(settings)}},
		Notes: []string{"Muse Code runs hooks without your environment, so add TERMA_CONFIG_DIR, TERMA_STATE_DIR and XDG_DATA_HOME to each hook command when you move them"},
	}, nil
}
