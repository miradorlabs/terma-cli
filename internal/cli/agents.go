package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"slices"

	"github.com/spf13/cobra"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/doctor"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookmgr"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/relay/daemon"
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
}

func (app *App) newAgentsCommand() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:    "agents",
		Hidden: true,
		Short:  "List coding agents terma recognizes and whether they are installed and connected",
		Long: `List the coding agents terma recognizes on this machine, whether each is supported
on this OS, installed locally, connected to terma, and readable for past-session history.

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
	v := app.discoverAgents(cmd.Context())
	if asJSON {
		return output.Render(cmd.OutOrStdout(), output.FormatJSON, output.Table{}, v)
	}
	return renderAgentsTable(cmd.OutOrStdout(), v)
}

func (app *App) discoverAgents(ctx context.Context) agentsView {
	addr, token := claim.DefaultAddr, ""
	if app.stateReady() {
		addr = daemon.Addr(claim.Dir(app.stateDir))
		token, _ = daemon.Token(app.stateDir)
	}
	exe := ""
	if app.hookExecutable != nil {
		exe, _ = app.hookExecutable()
	}
	connOpts := doctor.AgentConnectedOptions{
		Addr:        addr,
		Token:       token,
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
			setupFlag := ""
			if supported {
				setupFlag = a.Name()
			}
			rows = append(rows, agentRow{
				Name:        a.Name(),
				DisplayName: a.DisplayName(),
				Supported:   supported,
				Installed:   agentInstalled(ctx, a, supported),
				Connected:   supported && doctor.AgentConnected(a, connOpts),
				History:     supported && readsHistory,
				SetupFlag:   setupFlag,
			})
		}
	}
	return agentsView{SchemaVersion: agentsSchemaVersion, Agents: rows}
}

func agentInstalled(ctx context.Context, a agents.Agent, supported bool) bool {
	if p, ok := a.(agents.Present); ok {
		return p.Present()
	}
	if !supported {
		return a.Installed(ctx)
	}
	return slices.ContainsFunc(agents.Surfaces(a), func(s agents.Surface) bool {
		return s.Installed(ctx)
	})
}

func renderAgentsTable(w io.Writer, v agentsView) error {
	rows := make([][]string, 0, len(v.Agents))
	for _, a := range v.Agents {
		status := "coming soon"
		if a.Supported {
			status = "not connected"
			if a.Connected {
				status = "connected"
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
