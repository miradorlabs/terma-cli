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
	skillsDirs := []string{filepath.Join(dir, "skills")}
	if home, homeErr := os.UserHomeDir(); homeErr == nil && home != "" {
		skillsDirs = append(skillsDirs, filepath.Join(home, ".agents", "skills"))
	}
	return tooldiscovery.Inspect(tooldiscovery.Spec{
		Agent:           name,
		ConfigDir:       dir,
		SkillsDirs:      skillsDirs,
		RecursiveSkills: true,
		MCPSources: []tooldiscovery.MCPSource{
			{Path: filepath.Join(dir, "mcp.json"), Format: tooldiscovery.MCPFormatJSON, Key: "mcpServers"},
		},
		MCPInstall: &agents.MCPInstallTarget{
			Path:     filepath.Join(dir, "mcp.json"),
			Format:   agents.MCPInstallFormatJSON,
			Keys:     []string{"mcpServers"},
			URLField: "url",
			SignIn:   "pi mcp login {name}",
		},
	})
}

var _ agents.ToolsInspector = Agent{}
