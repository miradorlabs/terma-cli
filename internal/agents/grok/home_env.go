package grok

import "github.com/miradorlabs/terma-cli/internal/agents"

func (Agent) HomeEnv() map[string]string {
	return agents.EnvDirs(homeEnv)
}

var _ agents.HomeEnv = Agent{}
