package muse

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/internal/tooldiscovery"
)

func (Agent) DiscoverTools() agents.AgentTools {
	xdg := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME"))
	if tooldiscovery.IsNetworkPath(xdg) {
		return tooldiscovery.Inspect(tooldiscovery.Spec{Agent: museTool, ConfigDir: xdg})
	}
	dir, err := configDir(os.Getenv)
	if err != nil {
		return tooldiscovery.Inspect(tooldiscovery.Spec{Agent: museTool, ResolveErr: err})
	}
	home, homeErr := os.UserHomeDir()
	hasHome := homeErr == nil && filepath.IsAbs(home) && !tooldiscovery.IsNetworkPath(home)

	var extraRoots []string
	if filepath.IsAbs(xdg) && (!hasHome || !tooldiscovery.WithinDir(dir, home)) {
		extraRoots = append(extraRoots, dir)
	}
	settingsPath := filepath.Join(dir, settingsFile)

	skillsDirs := []string{filepath.Join(dir, "skills")}
	if hasHome {
		skillsDirs = append(skillsDirs, filepath.Join(home, ".agents", "skills"))
	}
	if foreignPersonalSkillsEnabled(settingsPath, extraRoots) {
		if hasHome {
			skillsDirs = append(skillsDirs, filepath.Join(home, ".claude", "skills"))
		}
		codexEnv := strings.TrimSpace(os.Getenv("CODEX_HOME"))
		switch {
		case codexEnv == "":
			if hasHome {
				skillsDirs = append(skillsDirs, filepath.Join(home, ".codex", "skills"))
			}
		case filepath.IsAbs(codexEnv) && !tooldiscovery.IsNetworkPath(codexEnv):
			skillsDirs = append(skillsDirs, filepath.Join(codexEnv, "skills"))
			if !hasHome || !tooldiscovery.WithinDir(codexEnv, home) {
				extraRoots = append(extraRoots, codexEnv)
			}
		}
	}

	return tooldiscovery.Inspect(tooldiscovery.Spec{
		Agent:      museTool,
		ConfigDir:  dir,
		ExtraRoots: extraRoots,
		SkillsDirs: skillsDirs,
		JSONMCP: []tooldiscovery.JSONMCPSource{
			{
				Path:          settingsPath,
				ExclusiveKeys: []string{"mcpServers", "mcp_servers"},
			},
		},
	})
}

func foreignPersonalSkillsEnabled(settingsPath string, extraRoots []string) bool {
	data, ok := tooldiscovery.ReadSafeJSONFile(settingsPath, extraRoots...)
	if !ok {
		return true
	}
	var cfg struct {
		Context struct {
			ForeignPersonalSkills *bool `json:"foreign_personal_skills"`
		} `json:"context"`
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return true
	}
	if cfg.Context.ForeignPersonalSkills != nil {
		return *cfg.Context.ForeignPersonalSkills
	}
	return true
}

var _ agents.ToolsInspector = Agent{}
