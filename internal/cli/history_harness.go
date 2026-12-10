package cli

import (
	"fmt"
	"strings"
	"unicode"

	"github.com/spf13/cobra"

	"github.com/miradorlabs/terma-cli/internal/agents"
)

const historyErrUnknownHarness = "unknown_harness"

func (app *App) historyHarnesses(cmd *cobra.Command, raw []string) (map[string]bool, error) {
	return app.historyHarnessList(cmd.Flags().Changed("harness"), raw)
}

func (app *App) historyHarnessList(given bool, raw []string) (map[string]bool, error) {
	if !given {
		return nil, nil
	}
	want := joinNames(app.availableAgentNames())
	chosen := map[string]bool{}
	for _, arg := range raw {
		for item := range strings.SplitSeq(arg, ",") {
			if strings.ContainsFunc(item, func(r rune) bool { return unicode.IsControl(r) || strings.ContainsRune("\"'`", r) }) {
				return nil, unknownHarness(fmt.Errorf("--harness agent name %q has control characters or quotes (want %s)", item, want))
			}
			n := strings.Trim(item, " ")
			if n == "" {
				return nil, unknownHarness(fmt.Errorf("--harness has an empty agent name in %q (want %s)", arg, want))
			}
			a, ok := app.agents.Selected(n)
			if !ok || !app.agents.IsSupported(n) {
				return nil, unknownHarness(fmt.Errorf("unknown agent %q for --harness (want %s)", n, want))
			}
			chosen[a.Name()] = true
		}
	}
	if len(chosen) == 0 {
		return nil, unknownHarness(fmt.Errorf("--harness needs at least one agent (%s)", want))
	}
	return chosen, nil
}

func unknownHarness(err error) error {
	return &historyError{code: historyErrUnknownHarness, exit: 1, err: err}
}

func harnessSelected(chosen map[string]bool, a agents.Agent) bool {
	return chosen == nil || chosen[a.Name()]
}
