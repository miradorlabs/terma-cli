package claude

import (
	"cmp"
	"context"
	"encoding/json"

	"github.com/miradorlabs/terma-cli/internal/agents/internal/contexttelemetry"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/session"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

var claudeSubagentDir = hookrun.AgentStateDir(name, "subagents")

func claudeSubagentPath(dir, sessionID, agentID string) string {
	return hookrun.SubagentEvidencePath(dir, claudeSubagentDir, sessionID, agentID)
}

func rememberClaudeSubagent(e hookrun.Env, sessionID, agentID string) {
	e.RememberSubagent(claudeSubagentDir, sessionID, agentID)
}

func knownClaudeSubagent(e hookrun.Env, sessionID, agentID string) bool {
	return e.KnownSubagent(claudeSubagentDir, sessionID, agentID)
}

func pruneClaudeSubagents(e hookrun.Env) { e.PruneSubagents(claudeSubagentDir) }

func subagentStart(ctx context.Context, env hookrun.Env) error {
	return claudeSubagent(ctx, env, semconv.TermaSubagentStartEvent)
}

func subagentStop(ctx context.Context, env hookrun.Env) error {
	return claudeSubagent(ctx, env, semconv.TermaSubagentEndEvent)
}

func claudeSubagent(ctx context.Context, env hookrun.Env, name string) error {
	in, err := readClaudeInput(env.Stdin)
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
	if name == semconv.TermaSubagentStartEvent {
		rememberClaudeSubagent(env, in.SessionID, in.AgentID)
	} else if !knownClaudeSubagent(env, in.SessionID, in.AgentID) {
		return nil
	}
	attrs := hookrun.AgentAttrs(map[string]any{semconv.GenAIMainAgentNameKey: claudeTool}, in.AgentID, in.AgentType)
	attrs[semconv.TermaAgentIsSubagentKey] = true
	attrs[semconv.TermaAgentTypeKey] = hookrun.SubagentType(in.AgentType)
	if session.ValidID(in.PromptID) {
		attrs[semconv.TermaTurnIDKey] = in.PromptID
	}
	env.EmitFor(r, spool.Event{Name: name, SessionID: in.SessionID, Attrs: attrs})
	if name == semconv.TermaSubagentEndEvent {
		id := contexttelemetry.AgentIdentity{
			AgentID:    in.AgentID,
			IsSubagent: true,
		}
		if hookrun.ShortLabel(in.AgentType) {
			id.AgentName = in.AgentType
		}
		captureClaudeCallResponsesForAgent(env, r, in.SessionID, in.AgentTranscriptPath, id)
	}
	return nil
}

func isClaudeAgentTool(name string) bool { return name == "Agent" || name == "Task" }

type claudeAgentResult struct {
	Status          string          `json:"status"`
	AgentID         string          `json:"agentId"`
	AgentType       string          `json:"agentType"`
	ResolvedModel   string          `json:"resolvedModel"`
	TotalDurationMs json.RawMessage `json:"totalDurationMs"`
}

func claudeSubagentCall(e hookrun.Env, r *hookrun.Repo, in *claudeHookInput) {
	var res claudeAgentResult
	if len(in.ToolResponse) == 0 || json.Unmarshal(in.ToolResponse, &res) != nil {
		e.Logf("%s tool without a readable response", in.ToolName)
		return
	}
	if !session.ValidID(res.AgentID) {
		e.Logf("%s tool response names no agent", in.ToolName)
		return
	}
	rememberClaudeSubagent(e, in.SessionID, res.AgentID)
	agentType := cmp.Or(res.AgentType, in.ToolInput.SubagentType)
	attrs := hookrun.AgentAttrs(map[string]any{semconv.GenAIMainAgentNameKey: claudeTool}, res.AgentID, agentType)
	attrs[semconv.TermaAgentIsSubagentKey] = true
	attrs[semconv.TermaAgentTypeKey] = hookrun.SubagentType(agentType)
	if session.ValidID(in.AgentID) && in.AgentID != res.AgentID {
		attrs[semconv.TermaAgentParentIDKey] = in.AgentID
	}
	hookrun.BoundedAttr(attrs, semconv.GenAIRequestModelKey, res.ResolvedModel)
	hookrun.BoundedAttr(attrs, semconv.GenAIToolCallIDKey, in.ToolUseID)
	if session.ValidID(in.PromptID) {
		attrs[semconv.TermaTurnIDKey] = in.PromptID
	}
	switch res.Status {
	case "async_launched", "completed":
		attrs[semconv.TermaOperationStatusKey] = res.Status
	default:
		attrs[semconv.TermaOperationStatusKey] = hookrun.UnknownValue
	}
	if value, _, ok := hookrun.JSONNumber(res.TotalDurationMs, true); ok {
		attrs[semconv.TermaOperationDurationMsKey] = int64(value)
	}
	e.EmitFor(r, spool.Event{Name: semconv.TermaSubagentCallEvent, SessionID: in.SessionID, Attrs: attrs})
}
