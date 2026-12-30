package antigravity

import "github.com/miradorlabs/terma-cli/internal/agents"

func (Agent) HomeEnv() map[string]string {
	return agents.EnvDirs("T3CODE_HOME")
}

var _ agents.HomeEnv = Agent{}
