package hermes

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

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
		return relayexport.Leave(dir, "run `hermes plugins disable terma` and delete the folder"), nil
	}
	if note, err := relayexport.LeaveChanged(filepath.Join(dir, pluginFile), "run `hermes plugins disable terma` and delete the folder"); note != "" || err != nil {
		return agents.RelayResult{Notes: []string{note}}, err
	}
	// Removing the files stops it either way; disabling keeps Hermes from looking for it.
	disabled := disablePlugin(ctx)
	// Only what terma wrote, and Python's cache of it, which is named for the file that holds
	// the token; that one goes last, for a run that fails halfway to find it again.
	names := []string{manifestFile}
	stem := strings.TrimSuffix(pluginFile, filepath.Ext(pluginFile))
	cached, _ := os.ReadDir(filepath.Join(dir, cacheDir))
	for _, e := range cached {
		if strings.HasPrefix(e.Name(), stem+".") {
			names = append(names, cacheDir+"/"+e.Name())
		}
	}
	result, err := relayexport.RemoveGenerated(dir, func(file string, data []byte) bool {
		return file != manifestFile || string(data) == hermesPluginManifest
	}, names...)
	if err != nil {
		return agents.RelayResult{}, err
	}
	if err := os.Remove(filepath.Join(dir, pluginFile)); err != nil {
		return agents.RelayResult{}, err
	}
	result.Paths = []string{dir}
	if _, linked := relayexport.LinkedFolder(dir); !linked {
		_ = os.Remove(dir) // stays when it holds anything else
	}
	if disabled != nil {
		result.Notes = append(result.Notes, fmt.Sprintf("Hermes: removed the plugin (%s) but could not disable it (%v). To finish, run `hermes plugins disable terma`.", dir, disabled))
	}
	return result, nil
}

// RelayFiles are the files that hold a relay's token.
func (Agent) RelayFiles(token string) (ours, others []string) {
	dir, err := pluginDir()
	if err != nil {
		return nil, nil
	}
	return relayexport.Files(token, filepath.Join(dir, pluginFile))
}

var _ agents.RelayExporter = Agent{}
