package codex

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"

	"github.com/miradorlabs/terma-cli/internal/agents/internal/contexttelemetry"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/session"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

func captureCodexDesktopActivity(ctx context.Context, e hookrun.Env, r *hookrun.Repo, in *codexHookInput) desktopCursor {
	if e.Spool == nil || !session.ValidID(in.SessionID) {
		return desktopCursor{}
	}
	if !codexDesktopRoute(e, r) {
		return desktopCursor{}
	}
	dir := filepath.Join(e.StateDir, codexDesktopCursorDir)
	if os.MkdirAll(dir, 0o700) != nil {
		return desktopCursor{}
	}
	path := filepath.Join(dir, hookrun.EvidenceID(codexRolloutID(in))+".json")
	unlock, err := hookrun.LockEvidence(path + ".lock")
	if err != nil {
		return desktopCursor{}
	}
	defer unlock()
	var cursor desktopCursor
	if b, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(b, &cursor)
	}
	ctx, cancel := context.WithTimeout(ctx, codexCaptureTimeout)
	defer cancel()
	turns := e.Turns(ctx)
	next, status, err := readDesktopActivity(ctx, codexRolloutID(in), in.TranscriptPath, cursor, turns.Admits, func(a desktopActivity) error {
		attrs := hookrun.AgentAttrs(hookrun.EvidenceAttrs(codexTool, sourceCodexRollout, "desktop"), in.AgentID, in.AgentType)
		if session.ValidID(in.AgentID) {
			attrs[semconv.TermaAgentIsSubagentKey] = true
			if hookrun.ShortLabel(in.AgentType) {
				attrs[semconv.TermaAgentTypeKey] = in.AgentType
			} else {
				attrs[semconv.TermaAgentTypeKey] = "subagent"
			}
		}
		attrs[semconv.TermaCaptureSurfaceKey] = semconv.TermaCaptureSurfaceDesktop
		hookrun.BoundedAttr(attrs, semconv.TermaTurnIDKey, a.TurnID)
		hookrun.BoundedAttr(attrs, semconv.GenAIRequestModelKey, a.Model)
		at := a.At
		if at.IsZero() || at.After(e.Time()) {
			at = e.Time()
		}
		ev := spool.Event{Time: at, SessionID: in.SessionID, TraceID: a.TraceID, Repository: r.Repository, Attrs: attrs}
		switch a.Kind {
		case "tool":
			ev.Name = semconv.TermaToolCallEvent
			attrs[semconv.GenAIToolCallIDKey] = a.ID
			attrs[semconv.GenAIToolNameKey] = a.ToolName
			attrs[semconv.GenAIToolTypeKey] = codexHostedToolType
			attrs[semconv.TermaOperationStatusKey] = "completed"
			if a.HasDuration {
				attrs[semconv.TermaOperationDurationMsKey] = a.DurationMs
			}
			attrs[semconv.GenAIToolCallArgumentsKey] = codexToolArguments(a.Input)
		case "compaction":
			ev.Name = semconv.TermaCompactionEvent
			attrs[semconv.GenAIConversationCompactedKey] = true
			attrs[semconv.TermaCompactionItemIDKey] = a.ID
			if a.Trigger != "" {
				attrs[semconv.TermaCompactionTriggerKey] = a.Trigger
			}
			if a.PreTokens > 0 {
				attrs[semconv.TermaCompactionPreTokensKey] = a.PreTokens
			}
			if a.PostTokens > 0 {
				attrs[semconv.TermaCompactionPostTokensKey] = a.PostTokens
			}
			contexttelemetry.ApplyContextWindowMap(attrs, a.ContextWindow, a.CompactionThreshold)
			if a.HasDuration {
				attrs[semconv.TermaOperationDurationMsKey] = a.DurationMs
			}
			if !a.StartedAt.IsZero() {
				ev.Time = a.StartedAt
			}
		default:
			return nil
		}
		if r.ProjectID != "" {
			attrs[hookrun.AttrProjectID] = r.ProjectID
		}
		return e.Spool.Append(turns.Routed(r, a.Cwd, ev))
	})
	if err != nil {
		e.Logf("desktop activity (%s): %v", status, err)
	}
	if next != cursor {
		if b, err := json.Marshal(next); err == nil {
			_ = hookrun.WriteState(path, b)
		}
	}
	return next
}

const codexHostedToolType = "extension"

func codexToolArguments(input string) any {
	bounded := boundedCodexContent(input)
	var v any
	if len(bounded) == len(input) && json.Unmarshal([]byte(input), &v) == nil {
		switch v.(type) {
		case map[string]any, []any:
			return v
		}
	}
	return bounded
}
