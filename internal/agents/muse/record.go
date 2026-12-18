package muse

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents/internal/winpath"
)

const museLineLimit = 8 << 20

type envelope struct {
	SchemaVersion int    `json:"schema_version"`
	ID            string `json:"id"`
	Stream        struct {
		ID string `json:"id"`
	} `json:"stream"`
	Sequence       int64           `json:"sequence"`
	RecordedAt     int64           `json:"recorded_at"`
	PayloadType    string          `json:"payload_type"`
	PayloadVersion int             `json:"payload_schema_version"`
	Payload        json.RawMessage `json:"payload"`
	RetainedFrame  string          `json:"retained_frame"`
	Children       []struct {
		RecordJSON string `json:"record_json"`
	} `json:"children"`
}

func (e envelope) at() time.Time { return time.UnixMicro(e.RecordedAt).UTC() }

const (
	typeMetadata     = "runtime.session.metadata"
	typeRuntime      = "runtime.session"
	typeEffectStart  = "tool_batch.effect.started"
	typeEffectEnd    = "tool_batch.effect.terminal"
	typeSpawn        = "subagent.control.spawn_accepted"
	typeChildBound   = "subagent.control.child_session_bound"
	typeResumed      = "session.resumed"
	typeEnd          = "session.end"
	typeBranch       = "session.workspace_branch.observed"
	payloadVersionV1 = 1
)

var handledTypes = map[string]bool{
	typeMetadata: true, typeRuntime: true, typeEffectStart: true, typeEffectEnd: true,
	typeChildBound: true, typeResumed: true, typeEnd: true, typeBranch: true,
}

func handled(e envelope) bool {
	if e.SchemaVersion != 1 {
		return false
	}
	if e.PayloadType == typeSpawn {
		return e.PayloadVersion >= payloadVersionV1
	}
	return handledTypes[e.PayloadType] && e.PayloadVersion == payloadVersionV1
}

type runPayload struct {
	Kind   string          `json:"kind"`
	RunID  string          `json:"run_id"`
	TaskID string          `json:"task_id"`
	Event  json.RawMessage `json:"event"`
}

type usage struct {
	Input     json.RawMessage `json:"input_tokens"`
	CacheRead json.RawMessage `json:"cache_read_tokens"`
	Cached    json.RawMessage `json:"cached_tokens"`
	Output    json.RawMessage `json:"output_tokens"`
	Reasoning json.RawMessage `json:"reasoning_tokens"`
	Reported  *bool           `json:"reported"`
}

type toolCall struct {
	CallID string `json:"call_id"`
	Name   string `json:"name"`
	Args   string `json:"args"`
}

type toolResult struct {
	CallID string `json:"tool_call_id"`
	Text   string `json:"text"`
}

type runEvent struct {
	Kind         string          `json:"kind"`
	Prompt       string          `json:"prompt"`
	Text         string          `json:"text"`
	MessageID    string          `json:"message_id"`
	Phase        string          `json:"phase"`
	Model        string          `json:"model"`
	DurationMS   json.RawMessage `json:"duration_ms"`
	FinishReason *string         `json:"finish_reason"`
	Usage        *usage          `json:"usage"`
	ToolCalls    []toolCall      `json:"tool_calls"`
	Results      []toolResult    `json:"results"`
	Record       json.RawMessage `json:"record"`
	Body         string          `json:"body"`
	Source       *struct {
		Source string `json:"source"`
	} `json:"source"`
	Payload *struct {
		Prompt string `json:"prompt"`
	} `json:"payload"`
	Status        string `json:"status"`
	ChildID       string `json:"child_id"`
	WorkflowRunID string `json:"workflow_run_id"`
	ModelID       string `json:"model_id"`
	Terminal      string `json:"terminal"`
	SessionStream struct {
		ID string `json:"id"`
	} `json:"session_stream"`
	RoutingReceipt *struct {
		Effort *struct {
			Resolved string `json:"resolved"`
		} `json:"effort"`
	} `json:"routing_receipt"`
	TaskKind                  string          `json:"task_kind"`
	TaskID                    string          `json:"task_id"`
	ContextWindow             json.RawMessage `json:"context_window"`
	ContextWindowTokens       json.RawMessage `json:"context_window_tokens"`
	CompactionThreshold       json.RawMessage `json:"compaction_threshold"`
	CompactionThresholdTokens json.RawMessage `json:"compaction_threshold_tokens"`
	PreTokens                 json.RawMessage `json:"pre_tokens"`
	TokensBefore              json.RawMessage `json:"tokens_before"`
	PostTokens                json.RawMessage `json:"post_tokens"`
	TokensAfter               json.RawMessage `json:"tokens_after"`
	Trigger                   string          `json:"trigger"`
	Reason                    string          `json:"reason"`
	Auto                      *bool           `json:"auto"`
	Summary                   string          `json:"summary"`
}

type attribution struct {
	Owner struct {
		OwnerType string `json:"owner_type"`
	} `json:"owner"`
	Quantity                  usage           `json:"quantity"`
	UsageFamily               string          `json:"usage_family"`
	UsageID                   string          `json:"usage_id"`
	Trigger                   string          `json:"trigger"`
	Reason                    string          `json:"reason"`
	Auto                      *bool           `json:"auto"`
	PreTokens                 json.RawMessage `json:"pre_tokens"`
	TokensBefore              json.RawMessage `json:"tokens_before"`
	PostTokens                json.RawMessage `json:"post_tokens"`
	TokensAfter               json.RawMessage `json:"tokens_after"`
	ContextWindow             json.RawMessage `json:"context_window"`
	ContextWindowTokens       json.RawMessage `json:"context_window_tokens"`
	CompactionThreshold       json.RawMessage `json:"compaction_threshold"`
	CompactionThresholdTokens json.RawMessage `json:"compaction_threshold_tokens"`
	Summary                   string          `json:"summary"`
}

type metadata struct {
	Build struct {
		Semver string `json:"semver"`
	} `json:"build"`
	ModelID                   string          `json:"model_id"`
	ProviderID                string          `json:"provider_id"`
	WorkspaceRoot             string          `json:"workspace_root"`
	SystemPrompt              string          `json:"system_prompt"`
	ContextWindow             json.RawMessage `json:"context_window"`
	ContextWindowTokens       json.RawMessage `json:"context_window_tokens"`
	CompactionThreshold       json.RawMessage `json:"compaction_threshold"`
	CompactionThresholdTokens json.RawMessage `json:"compaction_threshold_tokens"`
}

func (m *metadata) UnmarshalJSON(b []byte) error {
	type plain metadata
	if err := json.Unmarshal(b, (*plain)(m)); err != nil {
		return err
	}
	m.WorkspaceRoot = winpath.StripExtended(m.WorkspaceRoot)
	return nil
}

type effect struct {
	CallID  string `json:"call_id"`
	Kind    string `json:"kind"`
	Outcome struct {
		Kind string `json:"kind"`
	} `json:"outcome"`
}

type spawn struct {
	SubagentID        string `json:"subagent_id"`
	AdmittedExecution struct {
		Definition struct {
			ResolvedID string `json:"resolved_id"`
			Source     string `json:"source"`
		} `json:"definition"`
	} `json:"admitted_execution"`
}

type bound struct {
	ChildSessionID string `json:"child_session_id"`
	SubagentID     string `json:"subagent_id"`
}

type branch struct {
	Reference struct {
		Kind string `json:"kind"`
		Name string `json:"name"`
	} `json:"reference"`
}

type recordOf[T any] struct {
	Record T `json:"record"`
}

func decodeRecord[T any](raw json.RawMessage) (T, bool) {
	var r recordOf[T]
	err := json.Unmarshal(raw, &r)
	return r.Record, err == nil
}

func count(raw json.RawMessage) (int64, bool, bool) {
	if len(raw) == 0 || string(raw) == "null" {
		return 0, false, true
	}
	n, err := strconv.ParseInt(string(raw), 10, 64)
	if err != nil || n < 0 {
		return 0, true, false
	}
	return n, true, true
}

func readLine(br *bufio.Reader) (line []byte, n int64, complete bool, err error) {
	over := false
	for {
		chunk, err := br.ReadSlice('\n')
		n += int64(len(chunk))
		if !over && len(line)+len(chunk) <= museLineLimit {
			line = append(line, chunk...)
		} else {
			over, line = true, nil
		}
		switch {
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		case errors.Is(err, io.EOF):
			return nil, n, false, nil
		case err != nil:
			return nil, n, false, err
		case over:
			return nil, n, true, nil
		}
		return line, n, true, nil
	}
}
