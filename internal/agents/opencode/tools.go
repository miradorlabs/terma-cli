package opencode

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/internal/tooldiscovery"
)

func (Agent) DiscoverTools() agents.AgentTools {
	xdg := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME"))
	if tooldiscovery.IsNetworkPath(xdg) {
		return tooldiscovery.Inspect(tooldiscovery.Spec{Agent: name, ConfigDir: xdg})
	}
	dir, err := opencodeConfigDir()
	if err != nil {
		return tooldiscovery.Inspect(tooldiscovery.Spec{Agent: name, ResolveErr: err})
	}
	skillsDirs := []string{filepath.Join(dir, "skills")}
	if home, homeErr := os.UserHomeDir(); homeErr == nil && home != "" {
		skillsDirs = append(skillsDirs,
			filepath.Join(home, ".agents", "skills"),
			filepath.Join(home, ".claude", "skills"),
		)
	}
	configPath, otherConfigPath := filepath.Join(dir, "opencode.jsonc"), filepath.Join(dir, "opencode.json")
	if _, statErr := os.Stat(configPath); errors.Is(statErr, fs.ErrNotExist) {
		configPath, otherConfigPath = otherConfigPath, configPath
	}
	return tooldiscovery.Inspect(tooldiscovery.Spec{
		Agent:      name,
		ConfigDir:  dir,
		SkillsDirs: skillsDirs,
		MCPSources: []tooldiscovery.MCPSource{
			{Path: filepath.Join(dir, "opencode.jsonc"), Format: tooldiscovery.MCPFormatJSON, Key: "mcp"},
			{Path: filepath.Join(dir, "opencode.json"), Format: tooldiscovery.MCPFormatJSON, Key: "mcp"},
		},
		MCPInstall: &agents.MCPInstallTarget{
			Path:       configPath,
			OtherPaths: []string{otherConfigPath},
			Format:     agents.MCPInstallFormatJSON,
			Keys:       []string{"mcp"},
			NestedKey:  "servers",
			URLField:   "url",
			Extra:      map[string]any{"type": "remote"},
			SignIn:     "opencode mcp auth {name}",
		},
	})
}

var _ agents.ToolsInspector = Agent{}
