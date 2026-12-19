package copilot

import (
	"context"
	"os/exec"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
)

const (
	name    = "copilot"
	command = "copilot"
)

type Agent struct {
	ConfigDir string
}

func (Agent) Name() string        { return name }
func (Agent) DisplayName() string { return "GitHub Copilot" }

func (a Agent) Present() bool { return a.Installed(context.Background()) }

func (Agent) Installed(context.Context) bool {
	if _, err := exec.LookPath(command); err == nil {
		return true
	}
	return len(vscodeUserDirs(false)) > 0
}

func (a Agent) Surfaces() []agents.Surface {
	return []agents.Surface{{Name: name, DisplayName: "Copilot (beta)", Installed: a.Installed}}
}

func (Agent) Events() map[string]agents.Handler {
	return map[string]agents.Handler{
		"copilot-session-start":         sessionStart,
		"copilot-prompt":                prompt,
		"copilot-post-tool-use":         postToolUse,
		"copilot-post-tool-use-failure": postToolUseFailure,
		"copilot-stop":                  stop,
		"copilot-session-end":           sessionEnd,
	}
}

func (Agent) FlushAfter() []string { return []string{"copilot-stop", "copilot-session-end"} }

func (Agent) Coverage() (attribution, telemetry agents.CapabilitySupport) {
	return agents.CapabilitySupport{Level: agents.SupportPartial, Note: "files its edit tools write; a file a shell command writes is not recorded"},
		agents.CapabilitySupport{Level: agents.SupportPartial, Note: "native OTLP through the local relay only; AI credits, no cost; the CLI exports when started through the shell function setup writes, VS Code from its agent host, and Copilot Chat's own agent in VS Code not at all"}
}

func (Agent) StateDirs() []string { return []string{copilotTitleStateDir} }

func (Agent) ContentConsented(c hookrun.Consent) bool { return titleConsented(c) }

var (
	_ agents.Covered        = Agent{}
	_ agents.Surfaced       = Agent{}
	_ agents.Agent          = Agent{}
	_ agents.Present        = Agent{}
	_ agents.StateKeeper    = Agent{}
	_ agents.ContentConsent = Agent{}
)
