package pi

import "github.com/miradorlabs/terma-cli/internal/agents"

func (Agent) HomeEnv() map[string]string {
	return agents.EnvDirs("PI_CODING_AGENT_DIR")
}

var _ agents.HomeEnv = Agent{}
