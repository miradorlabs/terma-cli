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
	skillsDirs := []string{filepath.Join(dir, "skills")}
	if home, homeErr := os.UserHomeDir(); homeErr == nil && home != "" {
		skillsDirs = append(skillsDirs,
			filepath.Join(home, ".agents", "skills"),
			filepath.Join(home, ".claude", "skills"),
		)
	}
	return tooldiscovery.Inspect(tooldiscovery.Spec{
		Agent:      name,
		ConfigDir:  dir,
		SkillsDirs: skillsDirs,
		MCPSources: []tooldiscovery.MCPSource{
			{Path: filepath.Join(dir, "opencode.jsonc"), Format: tooldiscovery.MCPFormatJSON, Key: "mcp"},
			{Path: filepath.Join(dir, "opencode.json"), Format: tooldiscovery.MCPFormatJSON, Key: "mcp"},
		},
	})
}

var _ agents.ToolsInspector = Agent{}
