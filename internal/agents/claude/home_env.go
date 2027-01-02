package claude

import "github.com/miradorlabs/terma-cli/internal/agents"

func (Agent) HomeEnv() map[string]string {
	return agents.EnvDirs("CLAUDE_CONFIG_DIR")
}

var _ agents.HomeEnv = Agent{}
