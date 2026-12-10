package antigravity

import (
	"os"
	"path/filepath"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/internal/tooldiscovery"
)

func (a Agent) DiscoverTools() agents.AgentTools {
	home, err := os.UserHomeDir()
	if err != nil {
		return tooldiscovery.Inspect(tooldiscovery.Spec{Agent: a.Name(), ResolveErr: err})
	}
	geminiDir := filepath.Join(home, ".gemini")
	configDir := filepath.Join(geminiDir, "config")
	legacyDir := filepath.Join(geminiDir, "antigravity")
	return tooldiscovery.Inspect(tooldiscovery.Spec{
		Agent:             a.Name(),
		ConfigDir:         configDir,
		SkillsWritableDir: filepath.Join(configDir, "skills"),
		MCPWritablePaths:  []string{filepath.Join(configDir, "mcp_config.json")},
		SkillsDirs: []string{
			filepath.Join(geminiDir, "antigravity-cli", "skills"),
			filepath.Join(geminiDir, "skills"),
			filepath.Join(configDir, "skills"),
			filepath.Join(legacyDir, "skills"),
		},
		MCPSources: []tooldiscovery.MCPSource{
			{Path: filepath.Join(configDir, "mcp_config.json"), Format: tooldiscovery.MCPFormatJSON, Key: "mcpServers"},
			{Path: filepath.Join(legacyDir, "mcp_config.json"), Format: tooldiscovery.MCPFormatJSON, Key: "mcpServers", Foreign: true},
		},
		MCPInstall: &agents.MCPInstallTarget{
			Path:     filepath.Join(configDir, "mcp_config.json"),
			Format:   agents.MCPInstallFormatJSON,
			Keys:     []string{"mcpServers"},
			URLField: "serverUrl",
		},
	})
}

var _ agents.ToolsInspector = Agent{}
