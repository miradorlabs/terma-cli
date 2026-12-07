package cli

import (
	"fmt"
	"io"

	"github.com/spf13/cobra"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/ui/output"
)

const toolsSchemaVersion = 1

type toolsListOutput struct {
	SchemaVersion int                 `json:"schema_version"`
	Agents        []agents.AgentTools `json:"agents"`
}

func (app *App) newToolsCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:    "tools",
		Short:  "Inspect and install coding agent skills and MCP servers",
		Long:   "Inspect user-level skills and MCP servers and install skills for supported coding agents.",
		Hidden: true,
	}
	cmd.AddCommand(app.newToolsListCommand())
	cmd.AddCommand(app.newToolsInstallCommand())
	return cmd
}

func (app *App) newToolsListCommand() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List installed user-level skills and MCP servers across supported agents",
		Long: `List user-level skills and MCP server names across supported coding agents.
Strictly read-only and offline: nothing is written, no network calls are made,
and MCP secrets (env, headers, args, credentials) are never printed.
Use --json for machine-readable output.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return app.runToolsList(cmd, asJSON)
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print discovered skills and MCP servers as JSON")
	return cmd
}

func (app *App) runToolsList(cmd *cobra.Command, asJSON bool) error {
	if app.flags.output != "" {
		switch format, err := app.resolveFormat(); {
		case err != nil:
			return err
		case format == output.FormatJSON:
			asJSON = true
		case format != output.FormatTable:
			return fmt.Errorf("tools list supports table and json output, not %s", format)
		}
	}
	discovered := app.agents.DiscoverTools()
	if discovered == nil {
		discovered = []agents.AgentTools{}
	}
	if asJSON {
		payload := toolsListOutput{
			SchemaVersion: toolsSchemaVersion,
			Agents:        discovered,
		}
		return output.Render(cmd.OutOrStdout(), output.FormatJSON, output.Table{}, payload)
	}
	renderToolsList(cmd.OutOrStdout(), discovered)
	return nil
}

func renderToolsList(w io.Writer, list []agents.AgentTools) {
	if len(list) == 0 {
		fmt.Fprintln(w, "No supported agents found.")
		return
	}
	for i, a := range list {
		if i > 0 {
			fmt.Fprintln(w)
		}
		fmt.Fprintf(w, "%s (%s)\n", output.SanitizeTerminal(a.Name), formatAgentWriteState(a))
		switch a.ConfigStatus {
		case agents.ConfigStatusMalformed, agents.ConfigStatusUnreadable, agents.ConfigStatusTooLarge:
			fmt.Fprintf(w, "  Config: %s\n", output.SanitizeTerminal(a.ConfigStatus))
		}
		if len(a.Skills) == 0 {
			fmt.Fprintln(w, "  Skills: none")
		} else {
			fmt.Fprintf(w, "  Skills (%d):\n", len(a.Skills))
			for _, s := range a.Skills {
				fmt.Fprintf(w, "    %s  %s\n", output.SanitizeTerminal(s.Name), output.SanitizeTerminal(s.Path))
			}
		}
		if len(a.MCPServers) == 0 {
			fmt.Fprintln(w, "  MCP servers: none")
		} else {
			fmt.Fprintf(w, "  MCP servers (%d):\n", len(a.MCPServers))
			for _, m := range a.MCPServers {
				line := fmt.Sprintf("    %s (%s)", output.SanitizeTerminal(m.Name), output.SanitizeTerminal(m.Transport))
				if m.Source != "" {
					line += "  " + output.SanitizeTerminal(m.Source)
				}
				if !m.Writable {
					line += " [read-only]"
				}
				fmt.Fprintln(w, line)
			}
		}
	}
}

func formatAgentWriteState(a agents.AgentTools) string {
	switch {
	case a.SkillsWritable && a.MCPWritable:
		return "writable"
	case !a.SkillsWritable && !a.MCPWritable:
		if a.SkillsReadOnlyReason != "" && a.SkillsReadOnlyReason == a.MCPReadOnlyReason {
			return "read-only: " + output.SanitizeTerminal(a.SkillsReadOnlyReason)
		}
		if a.SkillsReadOnlyReason != "" && a.MCPReadOnlyReason != "" {
			return "read-only: skills: " + output.SanitizeTerminal(a.SkillsReadOnlyReason) + "; mcp: " + output.SanitizeTerminal(a.MCPReadOnlyReason)
		}
		if a.SkillsReadOnlyReason != "" {
			return "read-only: " + output.SanitizeTerminal(a.SkillsReadOnlyReason)
		}
		if a.MCPReadOnlyReason != "" {
			return "read-only: " + output.SanitizeTerminal(a.MCPReadOnlyReason)
		}
		return "read-only"
	case !a.SkillsWritable:
		if a.SkillsReadOnlyReason != "" {
			return "skills read-only: " + output.SanitizeTerminal(a.SkillsReadOnlyReason)
		}
		return "skills read-only"
	default:
		if a.MCPReadOnlyReason != "" {
			return "mcp read-only: " + output.SanitizeTerminal(a.MCPReadOnlyReason)
		}
		return "mcp read-only"
	}
}
