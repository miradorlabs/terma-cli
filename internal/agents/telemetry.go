package agents

import (
	"context"

	"github.com/miradorlabs/terma-cli/internal/harness"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
)

type RelayConfig struct {
	Endpoint    string
	Token       string
	HookCommand []string
}

type RelayResult struct {
	Paths   []string
	Notes   []string
	Pending bool
}

type RelayExporter interface {
	Agent
	ConfigureRelay(ctx context.Context, cfg RelayConfig) (RelayResult, error)
	UnconfigureRelay(ctx context.Context, token string) (RelayResult, error)
	RelayPointed(addr string) (pointed, known bool)
}

type RelayRefuser interface {
	RelayExporter
	RelayRefusal(ctx context.Context) error
}

type RelayChecker interface {
	RelayProblem(addr string) (detail, fix string, ok bool)
}

type RelayTokenChecker interface {
	RelayTokenCurrent(token string) (tokenMatches, known bool)
}

type Labeled interface {
	Tool() string
}

func Tool(a Agent) string {
	if l, ok := a.(Labeled); ok {
		return l.Tool()
	}
	return a.Name()
}

type Exporting interface {
	Agent
	Harness() harness.Harness
}

type MachineRefresher interface {
	Agent
	RefreshMachine() (path string, changed bool, err error)
}

type StaticMachineRefresher interface {
	MachineRefresher
	RefreshMachineStatic() (path string, changed bool, err error)
}

type ContentConsent interface {
	ContentConsented(hookrun.Consent) bool
}

type StatusLiner interface {
	Agent
	InstallStatusLine() (bool, error)
	StatusLineState(cwd string) (StatusLineState, error)
	RemoveStatusLine() (bool, error)
}

type StatusLineState struct {
	ConfigPath string
	Installed  bool
	Renderer   string
	Stacked    bool
	Disabled   bool
	Replaced   bool
	Overrides  []string
}

type StateKeeper interface {
	Agent
	StateDirs() []string
}

type Notifier interface {
	Agent
	RemoveNotifier() (bool, error)
}

type EmissionChecker interface {
	Agent
	EmissionStatus(root string) (harness.Status, error)
	TelemetrySwitch() string
}
