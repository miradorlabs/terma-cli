package copilot

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/internal/tooldiscovery"
)

func (Agent) DiscoverTools() agents.AgentTools {
	envDir := strings.TrimSpace(os.Getenv("COPILOT_HOME"))
	if tooldiscovery.IsNetworkPath(envDir) {
		return tooldiscovery.Inspect(tooldiscovery.Spec{Agent: name, ConfigDir: envDir})
	}
	dir, err := copilotHome()
	if err != nil {
		return tooldiscovery.Inspect(tooldiscovery.Spec{Agent: name, ResolveErr: err})
	}
	skillsDirs := []string{filepath.Join(dir, "skills")}
	if home, homeErr := os.UserHomeDir(); homeErr == nil && home != "" {
		skillsDirs = append(skillsDirs, filepath.Join(home, ".agents", "skills"))
	}
	return tooldiscovery.Inspect(tooldiscovery.Spec{
		Agent:      name,
		ConfigDir:  dir,
		SkillsDirs: skillsDirs,
		MCPSources: []tooldiscovery.MCPSource{
			{Path: filepath.Join(dir, "mcp-config.json"), Format: tooldiscovery.MCPFormatJSON, Key: "mcpServers"},
		},
		MCPInstall: &agents.MCPInstallTarget{
			Path:     filepath.Join(dir, "mcp-config.json"),
			Format:   agents.MCPInstallFormatJSON,
			Keys:     []string{"mcpServers"},
			URLField: "url",
			Extra:    map[string]any{"type": "http", "tools": []string{"*"}},
			SignIn:   "/mcp auth {name}",
		},
	})
}

var _ agents.ToolsInspector = Agent{}
