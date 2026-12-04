package grok

import (
	"path/filepath"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/internal/tooldiscovery"
)

func (Agent) DiscoverTools() agents.AgentTools {
	dir, err := grokHome()
	if err != nil {
		return tooldiscovery.Inspect(tooldiscovery.Spec{Agent: name, ResolveErr: err})
	}
	return tooldiscovery.Inspect(tooldiscovery.Spec{
		Agent:     name,
		ConfigDir: dir,
		SkillsDir: filepath.Join(dir, "skills"),
		TOMLMCP:   []string{filepath.Join(dir, configFileName)},
	})
}

var _ agents.ToolsInspector = Agent{}
