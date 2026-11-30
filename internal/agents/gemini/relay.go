package gemini

import (
	"context"

	"github.com/miradorlabs/terma-cli/internal/agents"
)

func (Agent) ConfigureRelay(ctx context.Context, cfg agents.RelayConfig) (agents.RelayResult, error) {
	settings, extension, err := connectRelay(cfg.Endpoint+"/"+cfg.Token, cfg.HookCommand)
	return agents.RelayResult{Paths: []string{settings, extension}}, err
}

func (Agent) UnconfigureRelay(_ context.Context, token string) (agents.RelayResult, error) {
	paths, err := disconnectRelay(token)
	return agents.RelayResult{Paths: paths}, err
}

var _ agents.RelayExporter = Agent{}
