package grok

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"math"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/session"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

var subagentDir = hookrun.AgentStateDir(name, "subagents")

const (
	toolSpawnSubagent = "spawn_subagent"
	toolTaskOutput    = "get_command_or_subagent_output"
	toolKillTask      = "kill_command_or_subagent"
)

func subagentStart(ctx context.Context, env hookrun.Env) error {
	in, err := readInput(env.Stdin)
	if err != nil {
		env.Logf("%v", err)
		return nil
	}
	if !session.ValidID(in.SessionID) || !session.ValidID(in.SubagentID) || in.SubagentID == in.SessionID {
		return nil
	}
	r, ok := env.Open(ctx, in.SubagentID, in.Cwd)
	if !ok {
		return nil
	}
	env.RememberSubagent(subagentDir, in.SessionID, in.SubagentID)
	extra := map[string]any{
		semconv.TermaAgentIDKey:         in.SubagentID,
		semconv.TermaAgentParentIDKey:   in.SessionID,
		semconv.TermaAgentIsSubagentKey: true,
		semconv.TermaAgentTypeKey:       hookrun.SubagentType(in.SubagentType),
	}
	if hookrun.ShortLabel(in.SubagentType) {
		extra[semconv.GenAIAgentNameKey] = in.SubagentType
	}
	env.StartSubagent(r, env.NewSession(r, in.SubagentID, name, ""), in.SessionID, true, extra)
	return nil
}

func subagentTool(ctx context.Context, env hookrun.Env, in *grokHookInput) {
	if in.child() || !session.ValidID(in.SessionID) {
		return
	}
	var events []spool.Event
	var launched string
	switch in.ToolName {
	case toolSpawnSubagent:
		if ev, child, ok := subagentCall(env, in); ok {
			events, launched = append(events, ev), child
		}
	case toolTaskOutput:
		events = subagentEnds(env, in, "TaskOutput")
	case toolKillTask:
		events = subagentEnds(env, in, "KillTask")
	}
	if len(events) == 0 {
		return
	}
	env.Cwd = cmp.Or(in.Cwd, env.Cwd)
	r, err := env.Repo(ctx)
	if err != nil {
		return
	}
	if launched != "" {
		env.RememberSubagent(subagentDir, in.SessionID, launched)
	}
	for _, ev := range events {
		env.EmitForSession(r, ev)
	}
}

type spawnResult struct {
	Type         string          `json:"type"`
	SubagentID   string          `json:"subagent_id"`
	SubagentType string          `json:"subagent_type"`
	DurationMs   json.RawMessage `json:"duration_ms"`
	Text         string          `json:"text"`
}

var (
	errSpawnUnreadable = errors.New("without a readable result")
	errSpawnNoChild    = errors.New("result names no subagent")
)

func subagentCall(env hookrun.Env, in *grokHookInput) (ev spool.Event, child string, ok bool) {
	attrs, child, err := parseSubagentCall(in.ToolResponse, in.SessionID, in.ToolUseID)
	if err != nil {
		env.Logf("%s %v", in.ToolName, err)
		return spool.Event{}, "", false
	}
	return spool.Event{Name: semconv.TermaSubagentCallEvent, SessionID: in.SessionID, Attrs: attrs}, child, true
}

func parseSubagentCall(response json.RawMessage, sessionID, toolUseID string) (map[string]any, string, error) {
	var res spawnResult
	if len(response) == 0 || json.Unmarshal(response, &res) != nil {
		return nil, "", errSpawnUnreadable
	}
	status, child := hookrun.UnknownValue, res.SubagentID
	switch res.Type {
	case "SubagentCompleted":
		status = "completed"
	case "Text":
		status, child = "async_launched", launchedInBackground(res.Text)
	}
	if !uuidShape.MatchString(child) || child == sessionID {
		return nil, "", errSpawnNoChild
	}
	kind := res.SubagentType
	if status == "async_launched" {
		kind = ""
	}
	attrs := hookrun.AgentAttrs(map[string]any{semconv.GenAIMainAgentNameKey: name}, child, kind)
	hookrun.BoundedAttr(attrs, semconv.GenAIToolCallIDKey, toolUseID)
	attrs[semconv.TermaOperationStatusKey] = status
	if status == "completed" {
		if value, _, ok := hookrun.JSONNumber(res.DurationMs, true); ok {
			attrs[semconv.TermaOperationDurationMsKey] = int64(value)
		}
	}
	return attrs, child, nil
}

const backgroundLaunch = "Subagent started in background.\nsubagent_id: "

func launchedInBackground(text string) string {
	rest, ok := strings.CutPrefix(text, backgroundLaunch)
	if !ok {
		return ""
	}
	id, _, _ := strings.Cut(rest, "\n")
	return id
}

type taskResult struct {
	TaskID       string          `json:"task_id"`
	Status       string          `json:"status"`
	ExitCode     json.RawMessage `json:"exit_code"`
	DurationSecs json.RawMessage `json:"duration_secs"`
	Outcome      string          `json:"outcome"`
}

func subagentEnds(env hookrun.Env, in *grokHookInput, want string) []spool.Event {
	return parseSubagentEnds(in.ToolResponse, want, in.SessionID, func(child string) bool {
		return env.KnownSubagent(subagentDir, in.SessionID, child)
	})
}

func parseSubagentEnds(response json.RawMessage, want, sessionID string, known func(string) bool) []spool.Event {
	var out struct {
		Type   string          `json:"type"`
		Result json.RawMessage `json:"Result"`
	}
	if json.Unmarshal(response, &out) != nil || out.Type != want {
		return nil
	}
	var raws []json.RawMessage
	if result := bytes.TrimSpace(out.Result); len(result) > 0 && result[0] == '[' {
		if json.Unmarshal(result, &raws) != nil {
			return nil
		}
	} else {
		raws = []json.RawMessage{result}
	}
	var events []spool.Event
	for _, raw := range raws {
		var task taskResult
		if json.Unmarshal(raw, &task) != nil || !session.ValidID(task.TaskID) || task.TaskID == sessionID {
			continue
		}
		var status string
		switch {
		case want == "TaskOutput" && task.Status == "completed" && exitedZero(task.ExitCode):
			status = "completed"
		case want == "KillTask" && task.Outcome == "killed":
			status = "aborted"
		default:
			continue
		}
		if !known(task.TaskID) {
			continue
		}
		attrs := hookrun.AgentAttrs(map[string]any{semconv.GenAIMainAgentNameKey: name}, task.TaskID, "")
		attrs[semconv.TermaOperationStatusKey] = status
		if status == "completed" {
			if secs, _, ok := hookrun.JSONNumber(task.DurationSecs, false); ok {
				attrs[semconv.TermaOperationDurationMsKey] = int64(math.Round(secs * 1000))
			}
		}
		events = append(events, spool.Event{Name: semconv.TermaSubagentEndEvent, SessionID: sessionID, Attrs: attrs})
	}
	return events
}

func exitedZero(raw json.RawMessage) bool {
	code, _, ok := hookrun.JSONNumber(raw, true)
	return ok && code == 0
}
