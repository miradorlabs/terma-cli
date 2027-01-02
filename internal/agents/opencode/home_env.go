package opencode

import "github.com/miradorlabs/terma-cli/internal/agents"

func (Agent) HomeEnv() map[string]string {
	return agents.EnvDirs("XDG_CONFIG_HOME")
}

var _ agents.HomeEnv = Agent{}
