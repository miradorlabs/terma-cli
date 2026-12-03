//go:build windows

package opencode

import (
	"context"
	"io/fs"

	"github.com/miradorlabs/terma-cli/internal/agents"
)

func (Agent) SourceSystem() string { return name }

func (Agent) DiscoverHistory(context.Context, agents.HistoryDiscoverOptions) ([]agents.HistoryFile, error) {
	return nil, nil
}

func (Agent) ReadHistory(context.Context, agents.HistoryFile, agents.HistoryReadOptions, func(agents.HistorySegment) error) error {
	return fs.ErrNotExist
}

func (Agent) StatHistorySession(context.Context, agents.HistoryFile, []agents.HistoryFile) (agents.HistorySessionSnapshot, error) {
	return agents.HistorySessionSnapshot{}, fs.ErrNotExist
}
