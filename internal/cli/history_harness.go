package cli

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/miradorlabs/terma-cli/internal/agents"
)

const historyErrUnknownHarness = "unknown_harness"

func (app *App) historyHarnesses(cmd *cobra.Command, names []string) (map[string]bool, error) {
	if !cmd.Flags().Changed("harness") {
		return nil, nil
	}
	chosen := map[string]bool{}
	for _, n := range names {
		n = strings.TrimSpace(n)
		if n == "" {
			continue
		}
		a, ok := app.agents.Selected(n)
		if !ok || !app.agents.IsSupported(n) {
			return nil, unknownHarness(fmt.Errorf("unknown agent %q for --harness (want %s)", n, joinNames(app.availableAgentNames())))
		}
		chosen[a.Name()] = true
	}
	if len(chosen) == 0 {
		return nil, unknownHarness(fmt.Errorf("--harness needs at least one agent (%s)", joinNames(app.availableAgentNames())))
	}
	return chosen, nil
}

func unknownHarness(err error) error {
	return &historyError{code: historyErrUnknownHarness, exit: 1, err: err}
}

func harnessSelected(chosen map[string]bool, a agents.Agent) bool {
	return chosen == nil || chosen[a.Name()]
}
