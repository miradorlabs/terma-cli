package omp

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/internal/tooldiscovery"
)

func (Agent) DiscoverTools() agents.AgentTools {
	envAgent := strings.TrimSpace(os.Getenv(envAgentDir))
	if tooldiscovery.IsNetworkPath(envAgent) {
		return tooldiscovery.Inspect(tooldiscovery.Spec{Agent: name, ConfigDir: envAgent})
	}
	envCfg := strings.TrimSpace(os.Getenv(envConfigDir))
	if envAgent == "" && tooldiscovery.IsNetworkPath(envCfg) {
		return tooldiscovery.Inspect(tooldiscovery.Spec{Agent: name, ConfigDir: envCfg})
	}
	dir, err := ompAgentDir()
	if err != nil {
		return tooldiscovery.Inspect(tooldiscovery.Spec{Agent: name, ResolveErr: err})
	}
	return tooldiscovery.Inspect(tooldiscovery.Spec{
		Agent:      name,
		ConfigDir:  dir,
		SkillsDirs: []string{filepath.Join(dir, "skills")},
		MCPSources: []tooldiscovery.MCPSource{
			{Path: filepath.Join(dir, "mcp.json"), Format: tooldiscovery.MCPFormatJSON, Key: "mcpServers"},
		},
		MCPInstall: &agents.MCPInstallTarget{
			Path:     filepath.Join(dir, "mcp.json"),
			Format:   agents.MCPInstallFormatJSON,
			Keys:     []string{"mcpServers"},
			URLField: "url",
			Extra:    map[string]any{"type": "http"},
		},
	})
}

var _ agents.ToolsInspector = Agent{}
