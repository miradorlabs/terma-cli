package gemini

import (
	"context"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/internal/relayexport"
)

// ConfigureRelay writes terma's exporter into Gemini CLI, sending to the local relay.
func (Agent) ConfigureRelay(ctx context.Context, cfg agents.RelayConfig) (agents.RelayResult, error) {
	settings, extension, err := connectRelay(cfg.Endpoint+"/"+cfg.Token, cfg.HookCommand)
	return agents.RelayResult{Paths: []string{settings, extension}}, err
}

// UnconfigureRelay removes terma's exporter from Gemini CLI.
func (Agent) UnconfigureRelay(_ context.Context, token string) (agents.RelayResult, error) {
	return disconnectRelay(token)
}

// RelayFiles are the files that hold a relay's token.
func (a Agent) RelayFiles(token string) (ours, others []string) {
	path, err := settingsPath()
	if err != nil {
		return nil, nil
	}
	return relayexport.Files(token, path)
}

var _ agents.RelayExporter = Agent{}
