package codex

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/internal/tooldiscovery"
)

func (Agent) DiscoverTools() agents.AgentTools {
	envDir := strings.TrimSpace(os.Getenv("CODEX_HOME"))
	if tooldiscovery.IsNetworkPath(envDir) {
		return tooldiscovery.Inspect(tooldiscovery.Spec{Agent: name, ConfigDir: envDir})
	}
	dir, err := codexHome()
	if err != nil {
		return tooldiscovery.Inspect(tooldiscovery.Spec{Agent: name, ResolveErr: err})
	}
	skillsDirs := []string{filepath.Join(dir, "skills")}
	if home, homeErr := os.UserHomeDir(); homeErr == nil && home != "" {
		skillsDirs = append(skillsDirs, filepath.Join(home, ".agents", "skills"))
	}
	return tooldiscovery.Inspect(tooldiscovery.Spec{
		Agent:      name,
		ConfigDir:  dir,
		SkillsDirs: skillsDirs,
		MCPSources: []tooldiscovery.MCPSource{
			{Path: filepath.Join(dir, codexConfigFile), Format: tooldiscovery.MCPFormatTOML},
		},
		MCPInstall: &agents.MCPInstallTarget{
			Path:     filepath.Join(dir, codexConfigFile),
			Format:   agents.MCPInstallFormatTOML,
			URLField: "url",
			SignIn:   "codex mcp login {name}",
		},
	})
}

var _ agents.ToolsInspector = Agent{}
