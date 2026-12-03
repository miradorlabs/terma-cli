package omp

import (
	"context"
	"slices"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

const sourceOmpSession = "omp_session"

type titleHookInput struct {
	SessionID string `json:"session_id"`
	Cwd       string `json:"cwd"`
	Title     string `json:"title"`
}

var ompTitleStateDir = hookrun.AgentStateDir(name, "titles")

func title(ctx context.Context, env hookrun.Env) error {
	in, err := hookrun.ReadInput[titleHookInput](env.Stdin)
	if err != nil {
		env.Logf("%v", err)
		return nil
	}
	sessionName := strings.TrimSpace(in.Title)
	if sessionName == "" {
		return nil
	}
	r, ok := env.Open(ctx, in.SessionID, in.Cwd)
	if !ok || !titleConsented(env.Consent(r)) {
		return nil
	}
	attrs := map[string]any{semconv.GenAIMainAgentNameKey: name, semconv.TermaEvidenceSourceKey: sourceOmpSession}
	hookrun.SpoolTitle(env, r, ompTitleStateDir, in.SessionID, attrs, func() (string, bool, error) {
		return sessionName, true, nil
	})
	return nil
}

func titleConsented(c hookrun.Consent) bool {
	return c.Global || slices.Contains(c.Agents, name)
}
