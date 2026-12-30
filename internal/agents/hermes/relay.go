package hermes

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/internal/relayexport"
)

// ConfigureRelay writes terma's exporter into Hermes, sending to the local relay.
func (Agent) ConfigureRelay(ctx context.Context, cfg agents.RelayConfig) (agents.RelayResult, error) {
	path, err := writePlugin(pluginConfig{Endpoint: cfg.Endpoint, Headers: relayexport.Headers(cfg),
		IncludePrompts: true, IncludeToolContent: true, HookCommand: cfg.HookCommand})
	result := agents.RelayResult{Paths: []string{path}}
	if err != nil {
		return result, err
	}
	if err := enablePlugin(ctx); err != nil {
		result.Pending = true
		result.Notes = append(result.Notes, fmt.Sprintf("Hermes: the plugin is written (%s) but not enabled: %v.", path, err))
	}
	return result, nil
}

// UnconfigureRelay disables terma's Hermes plugin and removes it.
func (Agent) UnconfigureRelay(ctx context.Context, token string) (agents.RelayResult, error) {
	dir, err := pluginDir()
	if err != nil {
		return agents.RelayResult{}, err
	}
	// The file terma writes the token to, not a copy of it kept beside the plugin.
	owned, err := relayexport.Holds(filepath.Join(dir, pluginFile), token)
	if errors.Is(err, fs.ErrNotExist) {
		return agents.RelayResult{}, nil
	}
	if err != nil {
		return agents.RelayResult{}, err
	}
	if !owned {
		return agents.RelayResult{Notes: []string{relayexport.LeftAlone(dir)}}, nil
	}
	// Removing the files stops it either way; disabling keeps Hermes from looking for it.
	disabled := disablePlugin(ctx)
	if err := os.RemoveAll(dir); err != nil {
		return agents.RelayResult{}, err
	}
	result := agents.RelayResult{Paths: []string{dir}}
	if disabled != nil {
		result.Notes = append(result.Notes, fmt.Sprintf("Hermes: removed the plugin (%s) but could not disable it: %v.", dir, disabled))
	}
	return result, nil
}

var _ agents.RelayExporter = Agent{}
