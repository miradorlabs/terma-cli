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
	dir := filepath.Join(home, ".gemini", "antigravity")
	return tooldiscovery.Inspect(tooldiscovery.Spec{
		Agent:     a.Name(),
		ConfigDir: dir,
		SkillsDir: filepath.Join(dir, "skills"),
		JSONMCP:   []tooldiscovery.JSONMCPSource{{Path: filepath.Join(dir, "mcp_config.json"), Key: "mcpServers"}},
	})
}

var _ agents.ToolsInspector = Agent{}
