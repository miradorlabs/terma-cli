package muse

import (
	"os"
	"path/filepath"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/internal/tooldiscovery"
)

func (Agent) DiscoverTools() agents.AgentTools {
	xdg := os.Getenv("XDG_CONFIG_HOME")
	if tooldiscovery.IsNetworkPath(xdg) {
		return tooldiscovery.Inspect(tooldiscovery.Spec{Agent: museTool, ConfigDir: xdg})
	}
	dir, err := configDir(os.Getenv)
	if err != nil {
		return tooldiscovery.Inspect(tooldiscovery.Spec{Agent: museTool, ResolveErr: err})
	}
	var extraRoots []string
	if filepath.IsAbs(xdg) {
		extraRoots = []string{xdg}
	}
	return tooldiscovery.Inspect(tooldiscovery.Spec{
		Agent:      museTool,
		ConfigDir:  dir,
		ExtraRoots: extraRoots,
		SkillsDirs: []string{filepath.Join(dir, "skills")},
		JSONMCP: []tooldiscovery.JSONMCPSource{
			{Path: filepath.Join(dir, settingsFile), Key: "mcpServers"},
			{Path: filepath.Join(dir, "mcp.json"), Key: "mcpServers"},
		},
	})
}

var _ agents.ToolsInspector = Agent{}
