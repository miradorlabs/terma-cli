package hermes

import "github.com/miradorlabs/terma-cli/internal/agents"

func (Agent) HomeEnv() map[string]string {
	return agents.EnvDirs("HERMES_HOME")
}

var _ agents.HomeEnv = Agent{}
