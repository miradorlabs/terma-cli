package cli

import (
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/skillinstall"
	"github.com/miradorlabs/terma-cli/internal/ui/output"
)

func (app *App) newToolsInstallCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "install",
		Short: "Install user-level tools for supported coding agents",
		Long:  "Install user-level skills and the Terma MCP server into writable configuration for supported coding agents.",
	}
	cmd.AddCommand(app.newToolsInstallSkillCommand())
	cmd.AddCommand(app.newToolsInstallMCPCommand())
	return cmd
}

type toolsInstallSkillOptions struct {
	source    string
	skill     string
	versionID string
	agents    []string
	force     bool
	asJSON    bool
}

func (app *App) newToolsInstallSkillCommand() *cobra.Command {
	var opts toolsInstallSkillOptions
	cmd := &cobra.Command{
		Use:   "skill",
		Short: "Install a skill from skills.sh for selected coding agents",
		Long: `Download a skill from the repository's default branch (HEAD) and install it
into the user-level skills directory for each selected coding agent.
Existing unmanaged skill directories and managed skills from a different source
are preserved unless --force is set.
--version-id is recorded as caller-supplied metadata in .terma-managed.json.
Use --json for machine-readable output.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return app.runToolsInstallSkill(cmd, opts)
		},
	}
	cmd.Flags().StringVar(&opts.source, "source", "", "skills.sh URL or owner/repo source")
	cmd.Flags().StringVar(&opts.skill, "skill", "", "skill slug to install (inferred from source URL when present)")
	cmd.Flags().StringVar(&opts.versionID, "version-id", "", "optional skill version identifier recorded in managed metadata")
	cmd.Flags().StringSliceVar(&opts.agents, "agent", nil, "supported coding agent to install into (repeatable or comma-separated)")
	cmd.Flags().BoolVar(&opts.force, "force", false, "replace an existing unmanaged skill directory")
	cmd.Flags().BoolVar(&opts.asJSON, "json", false, "print the installation result as JSON")
	return cmd
}

func (app *App) runToolsInstallSkill(cmd *cobra.Command, opts toolsInstallSkillOptions) error {
	asJSON := opts.asJSON
	if app.flags.output != "" {
		switch format, err := app.resolveFormat(); {
		case err != nil:
			return err
		case format == output.FormatJSON:
			asJSON = true
		case format != output.FormatTable:
			return fmt.Errorf("tools install skill supports table and json output, not %s", format)
		}
	}

	if _, err := skillinstall.ParseSource(opts.source, opts.skill); err != nil {
		return err
	}
	if _, err := skillinstall.ValidateVersionID(opts.versionID); err != nil {
		return err
	}
	if !hasRequestedAgent(opts.agents) {
		return errors.New("select at least one agent with --agent")
	}

	targets, err := resolveSkillInstallTargets(app.agents.DiscoverTools(), opts.agents)
	if err != nil {
		return err
	}

	result, err := app.skillsInstaller().Install(cmd.Context(), skillinstall.Request{
		Source:    opts.source,
		Skill:     opts.skill,
		VersionID: opts.versionID,
		Force:     opts.force,
		Targets:   targets,
		Warn:      cmd.ErrOrStderr(),
	})
	if err != nil {
		return err
	}

	if asJSON {
		return output.Render(cmd.OutOrStdout(), output.FormatJSON, output.Table{}, result)
	}
	renderToolsInstallSkill(cmd.OutOrStdout(), result)
	return nil
}

func resolveSkillInstallTargets(discovered []agents.AgentTools, requested []string) ([]skillinstall.Target, error) {
	if len(requested) == 0 {
		return nil, errors.New("select at least one agent with --agent")
	}
	byName := make(map[string]agents.AgentTools, len(discovered))
	supportedNames := make([]string, 0, len(discovered))
	for _, a := range discovered {
		byName[a.Name] = a
		supportedNames = append(supportedNames, a.Name)
	}
	slices.Sort(supportedNames)

	seen := map[string]struct{}{}
	targets := make([]skillinstall.Target, 0, len(requested))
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
		targets = append(targets, skillinstall.Target{
			Agent:          info.Name,
			SkillsDir:      info.SkillsInstallDir,
			Writable:       info.SkillsWritable,
			ReadOnlyReason: info.SkillsReadOnlyReason,
		})
	}
	if len(targets) == 0 {
		return nil, errors.New("select at least one agent with --agent")
	}
	return targets, nil
}

func renderToolsInstallSkill(w io.Writer, res skillinstall.Response) {
	fmt.Fprintf(w, "Installed %s (%s):\n", output.SanitizeTerminal(res.Skill), output.SanitizeTerminal(res.SourceURL))
	for _, item := range res.Installed {
		fmt.Fprintf(w, "  %s  %s\n", output.SanitizeTerminal(item.Agent), output.SanitizeTerminal(item.Path))
	}
}

func hasRequestedAgent(requested []string) bool {
	for _, raw := range requested {
		if strings.TrimSpace(raw) != "" {
			return true
		}
	}
	return false
}
