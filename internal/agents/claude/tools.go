package claude

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/internal/tooldiscovery"
)

func (Agent) DiscoverTools() agents.AgentTools {
	envDir := strings.TrimSpace(os.Getenv("CLAUDE_CONFIG_DIR"))
	if tooldiscovery.IsNetworkPath(envDir) {
		return tooldiscovery.Inspect(tooldiscovery.Spec{Agent: name, ConfigDir: envDir})
	}
	configPath, err := (exporter{}).ConfigPath()
	if err != nil {
		return tooldiscovery.Inspect(tooldiscovery.Spec{Agent: name, ResolveErr: err})
	}
	configDir := filepath.Dir(configPath)
	mcpPath := filepath.Join(configDir, ".claude.json")
	if envDir == "" {
		if home, homeErr := os.UserHomeDir(); homeErr == nil {
			mcpPath = filepath.Join(home, ".claude.json")
		}
	}
	return tooldiscovery.Inspect(tooldiscovery.Spec{
		Agent:      name,
		ConfigDir:  configDir,
		SkillsDirs: []string{filepath.Join(configDir, "skills")},
		MCPSources: []tooldiscovery.MCPSource{
			{Path: mcpPath, Format: tooldiscovery.MCPFormatJSON, Key: "mcpServers"},
		},
		MCPInstall: &agents.MCPInstallTarget{
			Path:     mcpPath,
			Format:   agents.MCPInstallFormatJSON,
			Keys:     []string{"mcpServers"},
			URLField: "url",
			Extra:    map[string]any{"type": "http"},
			SignIn:   "/mcp",
		},
	})
}

var _ agents.ToolsInspector = Agent{}
