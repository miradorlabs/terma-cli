package pi

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/internal/tooldiscovery"
)

func (Agent) DiscoverTools() agents.AgentTools {
	envDir := strings.TrimSpace(os.Getenv("PI_CODING_AGENT_DIR"))
	if tooldiscovery.IsNetworkPath(envDir) {
		return tooldiscovery.Inspect(tooldiscovery.Spec{Agent: name, ConfigDir: envDir})
	}
	dir, err := agentDir()
	if err != nil {
		return tooldiscovery.Inspect(tooldiscovery.Spec{Agent: name, ResolveErr: err})
	}
	home, homeErr := os.UserHomeDir()
	var extraRoots []string
	if envDir != "" && (homeErr != nil || !tooldiscovery.WithinDir(dir, home)) {
		extraRoots = []string{dir}
	}
	skillsDirs := []string{filepath.Join(dir, "skills")}
	if homeErr == nil && home != "" {
		skillsDirs = append(skillsDirs, filepath.Join(home, ".agents", "skills"))
	}
	return tooldiscovery.Inspect(tooldiscovery.Spec{
		Agent:      name,
		ConfigDir:  dir,
		ExtraRoots: extraRoots,
		SkillsDirs: skillsDirs,
		JSONMCP:    []tooldiscovery.JSONMCPSource{{Path: filepath.Join(dir, "mcp.json"), Key: "mcpServers"}},
	})
}

var _ agents.ToolsInspector = Agent{}
