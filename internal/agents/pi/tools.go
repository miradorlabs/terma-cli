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
	var extraRoots []string
	if envDir != "" {
		extraRoots = []string{envDir}
	}
	skillsDirs := []string{filepath.Join(dir, "skills")}
	if home, homeErr := os.UserHomeDir(); homeErr == nil && home != "" {
		skillsDirs = append(skillsDirs, filepath.Join(home, ".agents", "skills"))
	}
	return tooldiscovery.Inspect(tooldiscovery.Spec{
		Agent:      name,
		ConfigDir:  dir,
		ExtraRoots: extraRoots,
		SkillsDirs: skillsDirs,
	})
}

var _ agents.ToolsInspector = Agent{}
