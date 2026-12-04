package claude

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/internal/tooldiscovery"
)

func (Agent) DiscoverTools() agents.AgentTools {
	configPath, err := (exporter{}).ConfigPath()
	if err != nil {
		return tooldiscovery.Inspect(tooldiscovery.Spec{Agent: name, ResolveErr: err})
	}
	configDir := filepath.Dir(configPath)
	mcpPath := filepath.Join(configDir, ".claude.json")
	if strings.TrimSpace(os.Getenv("CLAUDE_CONFIG_DIR")) == "" {
		if home, homeErr := os.UserHomeDir(); homeErr == nil {
			mcpPath = filepath.Join(home, ".claude.json")
		}
	}
	return tooldiscovery.Inspect(tooldiscovery.Spec{
		Agent:     name,
		ConfigDir: configDir,
		SkillsDir: filepath.Join(configDir, "skills"),
		JSONMCP:   []tooldiscovery.JSONMCPSource{{Path: mcpPath, Key: "mcpServers"}},
	})
}

var _ agents.ToolsInspector = Agent{}
