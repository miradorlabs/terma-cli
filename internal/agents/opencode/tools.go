package opencode

import (
	"path/filepath"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/internal/tooldiscovery"
)

func (Agent) DiscoverTools() agents.AgentTools {
	dir, err := opencodeConfigDir()
	if err != nil {
		return tooldiscovery.Inspect(tooldiscovery.Spec{Agent: name, ResolveErr: err})
	}
	return tooldiscovery.Inspect(tooldiscovery.Spec{
		Agent:     name,
		ConfigDir: dir,
		SkillsDir: filepath.Join(dir, "skills"),
		JSONMCP: []tooldiscovery.JSONMCPSource{
			{Path: filepath.Join(dir, "opencode.jsonc"), Key: "mcp"},
			{Path: filepath.Join(dir, "opencode.json"), Key: "mcp"},
		},
	})
}

var _ agents.ToolsInspector = Agent{}
