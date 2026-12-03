package claude

import (
	"context"
	"slices"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

var claudeTitleStateDir = hookrun.AgentStateDir(name, "titles")

func captureClaudeTitle(ctx context.Context, e hookrun.Env, r *hookrun.Repo, in *claudeHookInput) {
	if in.TranscriptPath == "" || !titleConsented(e.Consent(r)) {
		return
	}
	attrs := map[string]any{semconv.GenAIMainAgentNameKey: claudeTool, semconv.TermaEvidenceSourceKey: sourceClaudeTranscript}
	hookrun.SpoolTitle(e, r, claudeTitleStateDir, in.SessionID, attrs, func() (string, bool, error) {
		if e.Routing != nil {
			turns := e.Turns(ctx)
			return readRoutedTranscriptTitle(in.TranscriptPath, in.SessionID, func(cwd string) bool { return turns.Exclusive(r, cwd) })
		}
		return readTranscriptTitle(in.TranscriptPath, in.SessionID)
	})
}

func titleConsented(c hookrun.Consent) bool {
	return c.Global || slices.Contains(c.Agents, name)
}
