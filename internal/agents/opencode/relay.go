package opencode

import (
	"context"
	"errors"
	"io/fs"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/internal/relayexport"
)

// ConfigureRelay points OpenCode's own exporter at the local relay.
func (a Agent) ConfigureRelay(_ context.Context, cfg agents.RelayConfig) (agents.RelayResult, error) {
	return relayexport.Native(exporter{dir: a.ConfigDir}, cfg)
}

// UnconfigureRelay removes the plugin that sends to the relay with token.
func (a Agent) UnconfigureRelay(_ context.Context, token string) (agents.RelayResult, error) {
	path, err := (exporter{dir: a.ConfigDir}).ConfigPath()
	if err != nil {
		return agents.RelayResult{}, err
	}
	// The plugin is a whole file with no journal: its token is what says whose it is.
	owned, err := relayexport.Holds(path, token)
	if errors.Is(err, fs.ErrNotExist) {
		return agents.RelayResult{}, nil
	}
	if err != nil {
		return agents.RelayResult{}, err
	}
	if !owned {
		return agents.RelayResult{Notes: []string{relayexport.LeftAlone(path)}}, nil
	}
	return relayexport.Unnative(exporter{dir: a.ConfigDir}, token)
}

// RelayPointed reports whether OpenCode's exporter sends to the relay at addr.
func (a Agent) RelayPointed(addr string) (bool, bool) {
	return relayexport.NativePointed(exporter{dir: a.ConfigDir}, addr), true
}

var _ agents.RelayExporter = Agent{}
