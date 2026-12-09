package cli

import (
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/mcpinstall"
	"github.com/miradorlabs/terma-cli/internal/ui/output"
)

const termaMCPServerName = "terma"

func (app *App) newToolsInstallMCPCommand() *cobra.Command {
	var (
		requested []string
		asJSON    bool
	)
	cmd := &cobra.Command{
		Use:   "mcp",
		Short: "Add the Terma MCP server for selected coding agents",
		Long: `Add the Terma MCP server to the user-level MCP configuration of each selected
coding agent, so the agent can find and read your past sessions.
Only the server's name and address are written: no token or credential is
stored, and the agent signs you in to Terma itself. An agent that already has
this server is left untouched, and a different server with the same name is
never replaced. Nothing is written unless every selected agent can be updated.
Use --json for machine-readable output.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return app.runToolsInstallMCP(cmd, requested, asJSON)
		},
	}
	cmd.Flags().StringSliceVar(&requested, "agent", nil, "supported coding agent to add the server to (repeatable or comma-separated)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the installation result as JSON")
	return cmd
}

func (app *App) runToolsInstallMCP(cmd *cobra.Command, requested []string, asJSON bool) error {
	if app.flags.output != "" {
		switch format, err := app.resolveFormat(); {
		case err != nil:
			return err
		case format == output.FormatJSON:
			asJSON = true
		case format != output.FormatTable:
			return fmt.Errorf("tools install mcp supports table and json output, not %s", format)
		}
	}
	if !hasRequestedAgent(requested) {
		return errors.New("select at least one agent with --agent")
	}
	targets, err := resolveMCPInstallTargets(app.agents.DiscoverTools(), requested)
	if err != nil {
		return err
	}
	cfg, err := app.loadConfig()
	if err != nil {
		return err
	}
	if err := cfg.CheckMCPURL(); err != nil {
		return err
	}
	result, err := mcpinstall.Install(mcpinstall.Request{Name: termaMCPServerName, URL: cfg.MCPURL, Targets: targets})
	if err != nil {
		return err
	}
	if asJSON {
		return output.Render(cmd.OutOrStdout(), output.FormatJSON, output.Table{}, result)
	}
	renderToolsInstallMCP(cmd.OutOrStdout(), result)
	return nil
}

func resolveMCPInstallTargets(discovered []agents.AgentTools, requested []string) ([]mcpinstall.Target, error) {
	byName := make(map[string]agents.AgentTools, len(discovered))
	supportedNames := make([]string, 0, len(discovered))
	for _, a := range discovered {
		if a.MCPInstall == nil {
			continue
		}
		byName[a.Name] = a
		supportedNames = append(supportedNames, a.Name)
	}
	slices.Sort(supportedNames)

	seen := map[string]struct{}{}
	targets := make([]mcpinstall.Target, 0, len(requested))
	for _, raw := range requested {
		name := strings.ToLower(strings.TrimSpace(raw))
		if name == "" {
			continue
		}
		if _, dup := seen[name]; dup {
			continue
		}
		seen[name] = struct{}{}
		info, ok := byName[name]
		if !ok {
			return nil, fmt.Errorf("unsupported agent %q (supported: %s)", raw, strings.Join(supportedNames, ", "))
		}
		targets = append(targets, mcpinstall.Target{
			Agent:          info.Name,
			Install:        info.MCPInstall,
			Writable:       info.MCPWritable,
			ReadOnlyReason: info.MCPReadOnlyReason,
		})
	}
	return targets, nil
}

func renderToolsInstallMCP(w io.Writer, res mcpinstall.Response) {
	fmt.Fprintf(w, "Terma MCP server %s (%s):\n", output.SanitizeTerminal(res.Server), output.SanitizeTerminal(res.URL))
	for _, item := range res.Installed {
		state := "added"
		if item.Status == mcpinstall.StatusAlreadyInstalled {
			state = "already there"
		}
		line := fmt.Sprintf("  %s  %s  %s", output.SanitizeTerminal(item.Agent), output.SanitizeTerminal(item.Path), state)
		if item.SignIn != "" {
			line += "  (sign in: " + output.SanitizeTerminal(item.SignIn) + ")"
		}
		fmt.Fprintln(w, line)
	}
}
