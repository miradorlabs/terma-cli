package omp

import (
	"os"

	"github.com/miradorlabs/terma-cli/internal/agents"
)

func (Agent) HomeEnv() map[string]string {
	env := agents.EnvDirs(envAgentDir)
	env[envConfigDir] = os.Getenv(envConfigDir)
	return env
}

var _ agents.HomeEnv = Agent{}
