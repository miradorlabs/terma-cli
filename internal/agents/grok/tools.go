package grok

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/pelletier/go-toml/v2"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/internal/tooldiscovery"
)

const (
	envClaudeSkillsEnabled = "GROK_CLAUDE_SKILLS_ENABLED"
	envClaudeMCPsEnabled   = "GROK_CLAUDE_MCPS_ENABLED"
	envCursorSkillsEnabled = "GROK_CURSOR_SKILLS_ENABLED"
	envCursorMCPsEnabled   = "GROK_CURSOR_MCPS_ENABLED"
)

type grokCompatFlags struct {
	claudeSkills bool
	claudeMCPs   bool
	cursorSkills bool
	cursorMCPs   bool
}

func (Agent) DiscoverTools() agents.AgentTools {
	envDir := strings.TrimSpace(os.Getenv(homeEnv))
	if tooldiscovery.IsNetworkPath(envDir) {
		return tooldiscovery.Inspect(tooldiscovery.Spec{Agent: name, ConfigDir: envDir})
	}
	dir, err := grokHome()
	if err != nil {
		return tooldiscovery.Inspect(tooldiscovery.Spec{Agent: name, ResolveErr: err})
	}
	home, homeErr := os.UserHomeDir()
	hasHome := homeErr == nil && filepath.IsAbs(home) && !tooldiscovery.IsNetworkPath(home)

	configPath := filepath.Join(dir, configFileName)
	compat := resolveGrokCompat(configPath)

	skillsDirs := []string{filepath.Join(dir, "skills")}
	if hasHome {
		skillsDirs = append(skillsDirs, filepath.Join(home, ".agents", "skills"))
		if compat.claudeSkills {
			skillsDirs = append(skillsDirs, filepath.Join(home, ".claude", "skills"))
		}
		if compat.cursorSkills {
			skillsDirs = append(skillsDirs, filepath.Join(home, ".cursor", "skills"))
		}
	}

	mcpSources := []tooldiscovery.MCPSource{
		{Path: configPath, Format: tooldiscovery.MCPFormatTOML},
	}
	if hasHome {
		if compat.claudeMCPs {
			mcpSources = append(mcpSources, tooldiscovery.MCPSource{
				Path:    filepath.Join(home, ".claude.json"),
				Format:  tooldiscovery.MCPFormatJSON,
				Key:     "mcpServers",
				Foreign: true,
			})
		}
		if compat.cursorMCPs {
			mcpSources = append(mcpSources, tooldiscovery.MCPSource{
				Path:    filepath.Join(home, ".cursor", "mcp.json"),
				Format:  tooldiscovery.MCPFormatJSON,
				Key:     "mcpServers",
				Foreign: true,
			})
		}
	}

	return tooldiscovery.Inspect(tooldiscovery.Spec{
		Agent:           name,
		ConfigDir:       dir,
		SkillsDirs:      skillsDirs,
		RecursiveSkills: true,
		MCPSources:      mcpSources,
		MCPInstall: &agents.MCPInstallTarget{
			Path:     configPath,
			Format:   agents.MCPInstallFormatTOML,
			URLField: "url",
		},
	})
}

func resolveGrokCompat(configPath string) grokCompatFlags {
	flags := grokCompatFlags{
		claudeSkills: true,
		claudeMCPs:   true,
		cursorSkills: true,
		cursorMCPs:   true,
	}
	data, status := tooldiscovery.ReadSafeFile(configPath)
	if status == agents.ConfigStatusOK && len(bytes.TrimSpace(data)) > 0 {
		var cfg struct {
			Compat struct {
				Claude struct {
					Skills *bool `toml:"skills"`
					MCPs   *bool `toml:"mcps"`
				} `toml:"claude"`
				Cursor struct {
					Skills *bool `toml:"skills"`
					MCPs   *bool `toml:"mcps"`
				} `toml:"cursor"`
			} `toml:"compat"`
		}
		if err := toml.Unmarshal(data, &cfg); err == nil {
			if cfg.Compat.Claude.Skills != nil {
				flags.claudeSkills = *cfg.Compat.Claude.Skills
			}
			if cfg.Compat.Claude.MCPs != nil {
				flags.claudeMCPs = *cfg.Compat.Claude.MCPs
			}
			if cfg.Compat.Cursor.Skills != nil {
				flags.cursorSkills = *cfg.Compat.Cursor.Skills
			}
			if cfg.Compat.Cursor.MCPs != nil {
				flags.cursorMCPs = *cfg.Compat.Cursor.MCPs
			}
		}
	}
	applyBoolEnv(envClaudeSkillsEnabled, &flags.claudeSkills)
	applyBoolEnv(envClaudeMCPsEnabled, &flags.claudeMCPs)
	applyBoolEnv(envCursorSkillsEnabled, &flags.cursorSkills)
	applyBoolEnv(envCursorMCPsEnabled, &flags.cursorMCPs)
	return flags
}

func applyBoolEnv(key string, dst *bool) {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return
	}
	if v, err := strconv.ParseBool(raw); err == nil {
		*dst = v
	}
}

var _ agents.ToolsInspector = Agent{}
