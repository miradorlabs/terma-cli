package hermes

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/internal/relayexport"
)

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

func (Agent) UnconfigureRelay(ctx context.Context, _ string) (agents.RelayResult, error) {
	dir, err := pluginDir()
	if err != nil {
		return agents.RelayResult{}, err
	}
	initPath := filepath.Join(dir, "__init__.py")
	if there, err := relayexport.FileThere(initPath); err != nil || !there {
		return agents.RelayResult{}, err
	}
	data, err := os.ReadFile(initPath)
	if err != nil {
		return agents.RelayResult{}, err
	}
	if !strings.Contains(string(data), hermesConfigSuffix) {
		return agents.RelayResult{}, nil
	}
	disabled := disablePlugin(ctx)
	if err := relayexport.RemoveOwnDir(dir, initPath); err != nil {
		return agents.RelayResult{}, err
	}
	result := agents.RelayResult{Paths: []string{dir}}
	if disabled != nil {
		result.Notes = append(result.Notes, fmt.Sprintf("Hermes: removed the plugin (%s) but could not disable it: %v.", dir, disabled))
	}
	return result, nil
}

var _ agents.RelayExporter = Agent{}
