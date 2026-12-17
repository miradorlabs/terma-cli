package cli

import (
	"errors"
	"fmt"
	"io"
	"slices"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/doctor"
	"github.com/miradorlabs/terma-cli/internal/ui/output"
)

func (app *App) setupStatusLine(errOut io.Writer, ui *setupUI, names []string, scoped bool) error {
	lines := doctor.StatusLineAgents(app.agents)
	for _, a := range lines {
		if !slices.Contains(names, a.Name()) {
			if scoped {
				continue
			}
			restored, err := a.RemoveStatusLine()
			if errors.Is(err, config.ErrStateWrite) {
				return fmt.Errorf("restore %s status line: %w", a.DisplayName(), err)
			}
			if ros, ok := config.ReadOnlyErrors(err); ok {
				for _, ro := range ros {
					ui.Warn(a.DisplayName()+" status line", readOnlyRemoveHint(ro.Path, false))
				}
			} else if err != nil {
				fmt.Fprintf(errOut, "Warning: could not restore %s's status line: %v\n", a.DisplayName(), err)
			} else if restored {
				ui.OK(a.DisplayName()+" status line", "restored to what it was before terma")
			}
			continue
		}
		label := "Status line"
		if len(lines) > 1 {
			label = a.DisplayName() + " status line"
		}
		before, _ := a.StatusLineState("")
		note, ok, err := wrapStatusLine(errOut, a)
		if errors.Is(err, config.ErrStateWrite) {
			return fmt.Errorf("wrap %s status line: %w", a.DisplayName(), err)
		}
		if ros, isRO := config.ReadOnlyErrors(err); isRO {
			for _, ro := range ros {
				ui.Warn(label, app.readOnlyAgentHint(a, ro.Path, ""))
			}
			continue
		}
		if ok {
			fmt.Fprintf(ui.Detail(), "\n%s\n", note)
			ui.OK(label, "reads your plan's usage windows")
			if before.Disabled {
				ui.Caution(label, fmt.Sprintf(`switched back on in %s (it was "enabled": false)`, output.TildePath(before.ConfigPath)))
			}
		} else {
			ui.Warn(label, "not wrapped — your plan's usage windows are not captured")
		}
	}
	return nil
}

func wrapStatusLine(errOut io.Writer, c agents.StatusLiner) (string, bool, error) {
	changed, err := c.InstallStatusLine()
	if errors.Is(err, config.ErrStateWrite) {
		return "", false, err
	}
	if _, ok := config.ReadOnlyErrors(err); ok {
		return "", false, err
	}
	if err != nil {
		fmt.Fprintf(errOut, "Warning: could not wrap %s's status line (%v); plan usage will not be captured.\n", c.DisplayName(), err)
		return "", false, nil
	}
	st, stErr := c.StatusLineState("")
	switch {
	case stErr != nil:
		return "", true, nil
	case changed && st.Renderer != "":
		return fmt.Sprintf("Status line: terma now reads the plan's usage windows from it; your own status line (%s) keeps running unchanged behind it.", output.SanitizeTerminal(st.Renderer)), true, nil
	case changed && st.Stacked:
		return fmt.Sprintf("Status line: terma now reads the plan's usage windows from it; %s's own status line stays as it was (`terma teardown` removes terma's).", c.DisplayName()), true, nil
	case changed:
		return "Status line: terma added one that shows model, context, cost and the plan's usage windows (`terma teardown` removes it).", true, nil
	default:
		return "Status line: already wrapped by terma.", true, nil
	}
}
