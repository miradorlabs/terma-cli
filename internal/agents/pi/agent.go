package pi

import (
	"context"
	"maps"
	"os/exec"
	"slices"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
)

const (
	name        = "pi"
	displayName = "Pi"
)

type Agent struct{}

func (Agent) Name() string        { return name }
func (Agent) DisplayName() string { return displayName }

func (Agent) Present() bool {
	_, err := exec.LookPath("pi")
	return err == nil
}

func (Agent) Installed(ctx context.Context) bool {
	d := detect(ctx)
	if _, old := tooOldVersion(d.Version); old {
		return false
	}
	return d.Found
}

func (Agent) DetectedVersion(ctx context.Context) string { return detect(ctx).Version }

func (a Agent) Surfaces() []agents.Surface {
	return []agents.Surface{{Name: name, DisplayName: displayName + " " + minimumVersion + "+ (beta)", Installed: a.Installed}}
}

func (Agent) Events() map[string]agents.Handler {
	events := hookrun.Extension{Tool: name}.Events(name)
	maps.Copy(events, coachEvents())
	return events
}

func (Agent) FlushAfter() []string { return []string{"pi-session-end"} }

func (Agent) Coverage() (attribution, telemetry agents.CapabilitySupport) {
	return agents.CapabilitySupport{Level: agents.SupportFull, Note: "files its write and edit tools change; a file a shell command writes is not recorded"},
		agents.CapabilitySupport{Level: agents.SupportFull, Note: "model calls with tokens and Pi's own cost, replies, tool calls, MCP calls, child-process subagents, prompts, session names and compactions ride terma's extension to the local relay; its hooks claim sessions and report edits"}
}

func (Agent) RefreshMachine() (string, bool, error) { return refreshExtension() }

func (Agent) ContentConsented(c hookrun.Consent) bool {
	return c.Global || slices.Contains(c.Agents, name)
}

var (
	_ agents.Covered          = Agent{}
	_ agents.Agent            = Agent{}
	_ agents.Present          = Agent{}
	_ agents.MachineRefresher = Agent{}
	_ agents.Surfaced         = Agent{}
	_ agents.VersionReporter  = Agent{}
	_ agents.ContentConsent   = Agent{}
)
