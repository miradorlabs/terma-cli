package cli

import (
	"fmt"
	"io"
	"os"

	"github.com/spf13/cobra"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/doctor"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookmgr"
	"github.com/miradorlabs/terma-cli/internal/ui/output"
)

const agentsSchemaVersion = 1

type agentsView struct {
	SchemaVersion int        `json:"schema_version"`
	Agents        []agentRow `json:"agents"`
}

type agentRow struct {
	Name        string `json:"name"`
	DisplayName string `json:"display_name"`
	Supported   bool   `json:"supported"`
	Installed   bool   `json:"installed"`
	Connected   bool   `json:"connected"`
	History     bool   `json:"history"`
	SetupFlag   string `json:"setup_flag"`

	selectable bool
}

func (app *App) newAgentsCommand() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:    "agents",
		Hidden: true,
		Short:  "List coding agents terma recognizes and whether they are installed and connected",
		Long: `List the coding agents terma recognizes on this machine, whether each is supported
on this OS, installed locally, connected to terma, and readable for past-session history.

An agent is reported as connected when terma's hooks or plugin are installed on disk
with a runnable terma binary, independent of sign-in, relay state, or state format.
User-installed hooks and plugins must match the current hook set or plugin template
(so an upgrade that changes them flips connected false until refreshed), whereas
managed hook configs report connected when any active runnable managed terma hook is
present.

Read-only and offline: nothing is written and no network calls are made.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return app.runAgents(cmd, asJSON) },
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the agents as JSON")
	return cmd
}

func (app *App) runAgents(cmd *cobra.Command, asJSON bool) error {
	if app.flags.output != "" {
		switch format, err := app.resolveFormat(); {
		case err != nil:
			return err
		case format == output.FormatJSON:
			asJSON = true
		case format != output.FormatTable:
			return fmt.Errorf("agents supports table and json output, not %s", format)
		}
	}
	v := app.discoverAgents()
	if asJSON {
		return output.Render(cmd.OutOrStdout(), output.FormatJSON, output.Table{}, v)
	}
	return renderAgentsTable(cmd.OutOrStdout(), v)
}

func (app *App) discoverAgents() agentsView {
	exe := ""
	if app.hookExecutable != nil {
		exe, _ = app.hookExecutable()
	}
	connOpts := doctor.AgentConnectedOptions{
		Exe:         exe,
		Env:         hookmgr.HookEnv(app.dir, app.stateDir, os.Getenv),
		ManagedRoot: app.managedRoot,
	}
	rows := make([]agentRow, 0)
	if app.agents == nil {
		return agentsView{SchemaVersion: agentsSchemaVersion, Agents: rows}
	}
	for _, supported := range []bool{true, false} {
		for _, a := range app.agents.All() {
			if app.agents.IsSupported(a.Name()) != supported {
				continue
			}
			_, readsHistory := a.(agents.HistorySource)
			selectable := app.agents.IsSelectable(a.Name())
			setupFlag := ""
			if supported {
				setupFlag = a.Name()
			}
			rows = append(rows, agentRow{
				Name:        a.Name(),
				DisplayName: a.DisplayName(),
				Supported:   supported,
				Installed:   agentInstalled(a),
				Connected:   selectable && doctor.AgentConnected(a, connOpts),
				History:     supported && readsHistory,
				SetupFlag:   setupFlag,
				selectable:  selectable,
			})
		}
	}
	return agentsView{SchemaVersion: agentsSchemaVersion, Agents: rows}
}

func agentInstalled(a agents.Agent) bool {
	p, ok := a.(agents.Present)
	return ok && p.Present()
}

func renderAgentsTable(w io.Writer, v agentsView) error {
	rows := make([][]string, 0, len(v.Agents))
	for _, a := range v.Agents {
		status := "coming soon"
		if a.selectable {
			status = "not connected"
			if a.Connected {
				status = "connected"
			}
			if !a.Supported {
				status += " (hooks only)"
			}
		}
		rows = append(rows, []string{a.DisplayName, a.Name, status, yesNo(a.Installed), yesNo(a.History)})
	}
	return output.Render(w, output.FormatTable, output.Table{
		Headers: []string{"AGENT", "NAME", "STATUS", "INSTALLED", "HISTORY"},
		Rows:    rows,
	}, v)
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}
