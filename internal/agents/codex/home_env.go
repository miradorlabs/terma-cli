package codex

import "github.com/miradorlabs/terma-cli/internal/agents"

func (Agent) HomeEnv() map[string]string {
	return agents.EnvDirs("CODEX_HOME")
}

var _ agents.HomeEnv = Agent{}
