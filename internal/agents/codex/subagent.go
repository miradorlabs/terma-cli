package codex

import (
	"cmp"
	"context"
	"path/filepath"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/session"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

func subagentStart(ctx context.Context, env hookrun.Env) error {
	return codexSubagent(ctx, env, semconv.TermaSubagentStartEvent)
}

func subagentStop(ctx context.Context, env hookrun.Env) error {
	return codexSubagent(ctx, env, semconv.TermaSubagentEndEvent)
}

func codexSubagent(ctx context.Context, env hookrun.Env, name string) error {
	in, err := readCodexHookInput(env.Stdin)
	if err != nil {
		env.Logf("%v", err)
		return nil
	}
	if !session.ValidID(in.SessionID) || !session.ValidID(in.AgentID) {
		return nil
	}
	env.Cwd = cmp.Or(in.Cwd, env.Cwd)
	r, err := env.Repo(ctx)
	if err != nil {
		return nil
	}
	attrs := hookrun.AgentAttrs(map[string]any{semconv.GenAIMainAgentNameKey: codexTool}, in.AgentID, in.AgentType)
	attrs[semconv.TermaAgentIsSubagentKey] = true
	attrs[semconv.TermaAgentTypeKey] = hookrun.SubagentType(in.AgentType)
	hookrun.BoundedAttr(attrs, semconv.GenAIRequestModelKey, in.Model)
	if session.ValidID(in.TurnID) {
		attrs[semconv.TermaTurnIDKey] = in.TurnID
	}
	if name == semconv.TermaSubagentStartEvent {
		if spawn, status := rolloutSpawn(ctx, in.AgentID, in.TranscriptPath); status == hookrun.StatusPresent {
			codexSpawnAttrs(attrs, semconv.TermaAgentParentIDKey, spawn)
		}
	}
	env.EmitFor(r, spool.Event{Name: name, SessionID: in.SessionID, Attrs: attrs})
	return nil
}

func codexRolloutID(in *codexHookInput) string {
	if session.ValidID(in.AgentID) && strings.Contains(filepath.Base(in.TranscriptPath), in.AgentID) {
		return in.AgentID
	}
	return in.SessionID
}

func codexSpawnAttrs(attrs map[string]any, parentKey string, spawn threadSpawn) {
	if !session.ValidID(spawn.ParentThreadID) {
		return
	}
	attrs[parentKey] = spawn.ParentThreadID
	if hookrun.ShortLabel(spawn.AgentNickname) {
		attrs[semconv.TermaAgentNicknameKey] = spawn.AgentNickname
	}
	if hookrun.ShortLabel(spawn.AgentPath) {
		attrs[semconv.TermaAgentPathKey] = spawn.AgentPath
	}
}
