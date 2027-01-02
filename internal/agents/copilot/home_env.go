package copilot

import "github.com/miradorlabs/terma-cli/internal/agents"

func (Agent) HomeEnv() map[string]string {
	return agents.EnvDirs("COPILOT_HOME", "VSCODE_APPDATA")
}

var _ agents.HomeEnv = Agent{}
