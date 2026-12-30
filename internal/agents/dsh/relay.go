package dsh

import (
	"context"
	"path/filepath"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/internal/relayexport"
)

// ConfigureRelay writes terma's exporter into DeepSeek Harness, sending to the local relay.
func (Agent) ConfigureRelay(ctx context.Context, cfg agents.RelayConfig) (agents.RelayResult, error) {
	path, err := writePlugin(pluginConfig{Endpoint: cfg.Endpoint, Headers: relayexport.Headers(cfg),
		IncludePrompts: true, IncludeToolContent: true, HookCommand: cfg.HookCommand})
	return agents.RelayResult{Paths: []string{path}}, err
}

// UnconfigureRelay removes terma's DeepSeek Harness plugin and its insert.
func (Agent) UnconfigureRelay(_ context.Context, token string) (agents.RelayResult, error) {
	return removePlugin(token)
}

// RelayFiles are the files that hold a relay's token.
func (Agent) RelayFiles(token string) (ours, others []string) {
	dir, err := home()
	if err != nil {
		return nil, nil
	}
	return relayexport.Files(token, filepath.Join(dir, "plugins", "terma-relay.mjs"))
}

var _ agents.RelayExporter = Agent{}
