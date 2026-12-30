package pi

import (
	"context"
	"os"
	"path/filepath"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/internal/relayexport"
)

// ConfigureRelay writes terma's exporter into Pi, sending to the local relay.
func (Agent) ConfigureRelay(ctx context.Context, cfg agents.RelayConfig) (agents.RelayResult, error) {
	dir, err := agentDir()
	if err != nil {
		return agents.RelayResult{}, err
	}
	path, err := writeExtension(filepath.Join(dir, "extensions", "terma.ts"), relayExtension(cfg))
	return agents.RelayResult{Paths: []string{path}}, err
}

// UnconfigureRelay removes terma's Pi extension.
func (Agent) UnconfigureRelay(_ context.Context, token string) (agents.RelayResult, error) {
	dir, err := agentDir()
	if err != nil {
		return agents.RelayResult{}, err
	}
	return relayexport.RemoveOwn(filepath.Join(dir, "extensions", "terma.ts"), token)
}

// agentDir is Pi's user configuration directory: PI_CODING_AGENT_DIR, else ~/.pi/agent.
func agentDir() (string, error) {
	if d := os.Getenv("PI_CODING_AGENT_DIR"); d != "" {
		return d, nil
	}
	home, err := os.UserHomeDir()
	return filepath.Join(home, ".pi", "agent"), err
}

// RelayFiles are the files that hold a relay's token.
func (Agent) RelayFiles(token string) (ours, others []string) {
	dir, err := agentDir()
	if err != nil {
		return nil, nil
	}
	return relayexport.Files(token, filepath.Join(dir, "extensions", "terma.ts"))
}

var _ agents.RelayExporter = Agent{}
