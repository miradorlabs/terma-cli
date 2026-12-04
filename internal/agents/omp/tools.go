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
	var extraRoots []string
	if envAgent != "" || envCfg != "" {
		if home, homeErr := os.UserHomeDir(); homeErr != nil || !tooldiscovery.WithinDir(dir, home) {
			extraRoots = []string{dir}
		}
	}
	return tooldiscovery.Inspect(tooldiscovery.Spec{
		Agent:      name,
		ConfigDir:  dir,
		ExtraRoots: extraRoots,
		SkillsDirs: []string{filepath.Join(dir, "skills")},
		JSONMCP:    []tooldiscovery.JSONMCPSource{{Path: filepath.Join(dir, "mcp.json"), Key: "mcpServers"}},
	})
}

var _ agents.ToolsInspector = Agent{}
