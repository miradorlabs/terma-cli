package codex

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"

	"github.com/miradorlabs/terma-cli/internal/agents/internal/contexttelemetry"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/semconv"

	"github.com/miradorlabs/terma-cli/internal/session"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

const codexReplyMaxText = 16 << 10

func captureCodexReplies(ctx context.Context, e hookrun.Env, r *hookrun.Repo, in *codexHookInput) (collected bool) {
	if e.Spool == nil || !session.ValidID(in.SessionID) || !repliesConsented(e.Consent(r)) {
		return false
	}
	dir := filepath.Join(e.StateDir, codexReplyCursorDir)
	rollout := codexRolloutID(in)
	path := filepath.Join(dir, hookrun.EvidenceID(rollout)+".json")
	if os.MkdirAll(dir, 0o700) != nil {
		return false
	}
	unlock, err := hookrun.LockEvidence(path + ".lock")
	if err != nil {
		return false
	}
	defer unlock()
	var cursor replyCursor
	b, readErr := os.ReadFile(path)
	if readErr == nil && json.Unmarshal(b, &cursor) != nil {
		e.Logf("invalid reply cursor; replaying rollout")
		cursor = replyCursor{}
	}
	ctx, cancel := context.WithTimeout(ctx, codexCaptureTimeout)
	defer cancel()
	turns := e.Turns(ctx)
	titleDest, titleMixed := cursor.TitleDest, cursor.TitleMixed
	admits := func(cwd string) bool {
		ok := turns.Admits(cwd)
		if e.Routing != nil {
			if key := turns.RouteKey(cwd); !ok || key == "" || (titleDest != "" && titleDest != key) {
				titleMixed = true
			} else {
				titleDest = key
			}
		}
		return ok
	}
	status := ""
	for {
		next, s, err := readRolloutReplies(ctx, rollout, in.TranscriptPath, cursor, codexReplyMaxText, admits, func(reply reply) error {
			attrs := hookrun.AgentAttrs(map[string]any{
				semconv.GenAIMainAgentNameKey: codexTool, semconv.TermaEvidenceSourceKey: sourceCodexRollout,
				semconv.TermaMessageIDKey: reply.ID, semconv.TermaMessageTextKey: reply.Text, semconv.TermaMessageTruncatedKey: reply.Truncated,
				hookrun.AttrProjectID: r.ProjectID,
			}, in.AgentID, in.AgentType)
			if session.ValidID(in.AgentID) {
				attrs[semconv.TermaAgentIsSubagentKey] = true
				if hookrun.ShortLabel(in.AgentType) {
					attrs[semconv.TermaAgentTypeKey] = in.AgentType
				} else {
					attrs[semconv.TermaAgentTypeKey] = "subagent"
				}
			}
			attrs[semconv.TermaCallCategoryKey] = semconv.TermaCallCategoryConversation
			contexttelemetry.ApplyContextWindowMap(attrs, reply.ContextWindow, reply.CompactionThreshold)
			for k, v := range map[string]string{semconv.TermaTurnIDKey: reply.TurnID, semconv.TermaMessagePhaseKey: reply.Phase, semconv.GenAIRequestModelKey: in.Model} {
				hookrun.BoundedAttr(attrs, k, v)
			}
			at := e.Time()
			if !reply.At.IsZero() && !reply.At.After(at) {
				at = reply.At
			}
			return e.Spool.Append(turns.Routed(r, reply.Cwd, spool.Event{Time: at, Name: semconv.TermaAssistantMessageEvent, SessionID: in.SessionID, TraceID: reply.TraceID, Repository: r.Repository, Global: e.Policy.Global(), Attrs: attrs}))
		})
		status = s
		next.TitleDest, next.TitleMixed = titleDest, titleMixed
		if err != nil {
			e.Logf("codex replies (%s): %v", status, err)
		}
		if next == cursor {
			break
		}
		if b, err := json.Marshal(next); err == nil {
			if err := hookrun.WriteState(path, b); err != nil {
				e.Logf("reply cursor: %v", err)
			}
		}
		cursor = next
		if status != "backlog" || err != nil {
			break
		}
	}
	if os.IsNotExist(readErr) {
		hookrun.PruneState(dir, e.Time().Add(-spool.MaxAge))
	}
	if e.Routing != nil {
		return status == "caught_up" && !cursor.Withheld && !cursor.TitleMixed && (cursor.TitleDest == "" || cursor.TitleDest == r.RouteKey())
	}
	return status == "caught_up" && !cursor.Withheld
}

func repliesConsented(c hookrun.Consent) bool {
	return c.Global || slices.Contains(c.Agents, name)
}
