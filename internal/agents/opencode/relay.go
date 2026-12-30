package opencode

import (
	"context"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/internal/relayexport"
)

// ConfigureRelay points OpenCode's own exporter at the local relay.
func (a Agent) ConfigureRelay(_ context.Context, cfg agents.RelayConfig) (agents.RelayResult, error) {
	return relayexport.Native(exporter{dir: a.ConfigDir}, cfg)
}

// UnconfigureRelay removes the plugin that sends to the relay with token: a whole file with no
// journal, whose token is what says whose it is.
func (a Agent) UnconfigureRelay(_ context.Context, token string) (agents.RelayResult, error) {
	path, err := (exporter{dir: a.ConfigDir}).ConfigPath()
	if err != nil {
		return agents.RelayResult{}, err
	}
	return relayexport.RemoveOwn(path, token)
}

// RelayPointed reports whether OpenCode's exporter sends to the relay at addr.
func (a Agent) RelayPointed(addr string) (bool, bool) {
	return relayexport.NativePointed(exporter{dir: a.ConfigDir}, addr), true
}

var _ agents.RelayExporter = Agent{}
