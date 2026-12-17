package omp

import (
	"context"
	"os/exec"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/harness"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
)

const (
	name        = "omp"
	displayName = "OMP"
)

type Agent struct {
	ConfigDir string
}

func (Agent) Name() string { return name }

func (Agent) DisplayName() string { return displayName }

func (Agent) Present() bool {
	_, err := exec.LookPath("omp")
	return err == nil
}

func (Agent) Installed(ctx context.Context) bool {
	if _, old := tooOld(ctx); old {
		return false
	}
	return exporter{}.Detect(ctx).Found
}

func (a Agent) Surfaces() []agents.Surface {
	return []agents.Surface{{Name: name, DisplayName: displayName + " " + minimumVersion + "+ (beta)", Installed: a.Installed}}
}

func (Agent) Events() map[string]agents.Handler {
	events := hookrun.Extension{Tool: name, ClaimParent: true}.Events(name)
	events["omp-notify"] = promptNotifications
	events["omp-command"] = promptCommand
	events["omp-title"] = title
	events["omp-context"] = contextObservation
	events["omp-compaction"] = compaction
	events["omp-skill"] = skillLoaded
	events[eventCoachTool] = coachTool
	events[eventCoachStop] = coachStop
	events[eventCoachInterrupt] = coachInterrupt
	return events
}

func (Agent) FlushAfter() []string { return []string{"omp-session-end", "omp-title"} }

func (a Agent) Harness() harness.Harness { return exporter{dir: a.ConfigDir} }

func (Agent) Coverage() (attribution, telemetry agents.CapabilitySupport) {
	return agents.CapabilitySupport{Level: agents.SupportFull},
		agents.CapabilitySupport{Level: agents.SupportFull, Note: "tokens, estimated cost, tool calls and subagents ride OMP's native OTLP spans to the local relay; terma's extension exports nothing and reports sessions, edit and write tool changes, subagent parents and an interactive session's name"}
}

func (Agent) StateDirs() []string { return []string{ompTitleStateDir, ompContextObservationDir} }

func (Agent) ContentConsented(c hookrun.Consent) bool { return titleConsented(c) }

func (Agent) RefreshMachine() (string, bool, error) { return refreshExtension() }

var (
	_ agents.Covered          = Agent{}
	_ agents.Exporting        = Agent{}
	_ agents.Agent            = Agent{}
	_ agents.Present          = Agent{}
	_ agents.Surfaced         = Agent{}
	_ agents.StateKeeper      = Agent{}
	_ agents.ContentConsent   = Agent{}
	_ agents.MachineRefresher = Agent{}
)
