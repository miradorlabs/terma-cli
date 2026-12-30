package claude

import (
	"context"
	"path/filepath"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/internal/relayexport"
)

// ConfigureRelay points Claude Code's own exporter at the local relay.
func (a Agent) ConfigureRelay(_ context.Context, cfg agents.RelayConfig) (agents.RelayResult, error) {
	return relayexport.Native(exporter{dir: a.ConfigDir}, cfg)
}

// UnconfigureRelay restores Claude Code's own exporter settings to what they were before setup.
func (a Agent) UnconfigureRelay(_ context.Context, token string) (agents.RelayResult, error) {
	return relayexport.Unnative(exporter{dir: a.ConfigDir}, token,
		"take the CLAUDE_CODE_ENABLE_TELEMETRY and OTEL_* entries out of its env, and otelHeadersHelper if it runs terma")
}

// RelayFiles are the files that hold a relay's token.
func (a Agent) RelayFiles(token string) (ours, others []string) {
	return relayexport.NativeFiles(exporter{dir: a.ConfigDir}, a.ConfigDir, token)
}

// HomeVariable names the folder of the settings at path.
func (Agent) HomeVariable(path string) (name, value string) {
	return "CLAUDE_CONFIG_DIR", filepath.Dir(path)
}

// RelayPointed reports whether Claude Code's exporter sends to the relay at addr.
func (a Agent) RelayPointed(addr string) (bool, bool) {
	return relayexport.NativePointed(exporter{dir: a.ConfigDir}, addr), true
}

var _ agents.RelayExporter = Agent{}

// Tool is the label Claude Code's hooks and trailers carry.
func (Agent) Tool() string { return "claude-code" }

var _ agents.Labeled = Agent{}
