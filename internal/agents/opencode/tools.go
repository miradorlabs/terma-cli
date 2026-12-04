package opencode

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/internal/tooldiscovery"
)

func (Agent) DiscoverTools() agents.AgentTools {
	xdg := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME"))
	if tooldiscovery.IsNetworkPath(xdg) {
		return tooldiscovery.Inspect(tooldiscovery.Spec{Agent: name, ConfigDir: xdg})
	}
	dir, err := opencodeConfigDir()
	if err != nil {
		return tooldiscovery.Inspect(tooldiscovery.Spec{Agent: name, ResolveErr: err})
	}
	home, homeErr := os.UserHomeDir()
	var extraRoots []string
	if xdg != "" && (homeErr != nil || !tooldiscovery.WithinDir(dir, home)) {
		extraRoots = []string{dir}
	}
	skillsDirs := []string{filepath.Join(dir, "skills")}
	if homeErr == nil && home != "" {
		skillsDirs = append(skillsDirs,
			filepath.Join(home, ".agents", "skills"),
			filepath.Join(home, ".claude", "skills"),
		)
	}
	return tooldiscovery.Inspect(tooldiscovery.Spec{
		Agent:      name,
		ConfigDir:  dir,
		ExtraRoots: extraRoots,
		SkillsDirs: skillsDirs,
		JSONMCP: []tooldiscovery.JSONMCPSource{
			{Path: filepath.Join(dir, "opencode.jsonc"), Key: "mcp"},
			{Path: filepath.Join(dir, "opencode.json"), Key: "mcp"},
		},
	})
}

var _ agents.ToolsInspector = Agent{}
