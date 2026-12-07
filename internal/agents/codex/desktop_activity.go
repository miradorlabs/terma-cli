package codex

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents/internal/contexttelemetry"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
)

type desktopActivity struct {
	Kind, ID, TurnID, TraceID, Model, ToolName, Input string
	Trigger                                           string
	PreTokens, PostTokens                             int64
	ContextWindow, CompactionThreshold                int64
	DurationMs                                        int64
	HasDuration                                       bool
	At, StartedAt                                     time.Time
	Cwd                                               string
}

type desktopCursor struct {
	Identity            string `json:"identity"`
	Offset              int64  `json:"offset"`
	Anchor              string `json:"anchor"`
	TurnID              string `json:"turn_id,omitempty"`
	TraceID             string `json:"trace_id,omitempty"`
	Model               string `json:"model,omitempty"`
	ContextWindow       int64  `json:"context_window,omitempty"`
	CompactionThreshold int64  `json:"compaction_threshold,omitempty"`
	CompactedTurn       string `json:"compacted_turn,omitempty"`
	CompactedInTurn     bool   `json:"compacted_in_turn,omitempty"`
	Skipping            bool   `json:"skipping,omitempty"`
	turnState
}

func readDesktopActivity(ctx context.Context, sessionID, transcript string, cursor desktopCursor, admits func(cwd string) bool, emit func(desktopActivity) error) (desktopCursor, string, error) {
	f, status := openCodexRollout(ctx, sessionID, transcript)
	if f == nil {
		return cursor, status, nil
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return cursor, "unreadable", err
	}
	head := make([]byte, min(st.Size(), 64<<10))
	n, err := f.ReadAt(head, 0)
	if err != nil && !errors.Is(err, io.EOF) {
		return cursor, "unreadable", err
	}
	first, _, _ := bytes.Cut(head[:n], []byte{'\n'})
	identity := fundingHash(rolloutFileIdentity(st) + string(first))
	if cursor.Identity != identity || cursor.Offset < 0 || cursor.Offset > st.Size() ||
		(cursor.Offset > 0 && cursor.Anchor != cursorAnchor(f, cursor.Offset)) {
		cursor = desktopCursor{Identity: identity}
	}
	cursor.recheck(admits)
	old := cursor
	checkpoint := func(s string, e error) (desktopCursor, string, error) {
		cursor.Anchor = cursorAnchor(f, cursor.Offset)
		return cursor, s, e
	}
	data := make([]byte, min(int64(codexTailLimit), st.Size()-cursor.Offset))
	n, err = f.ReadAt(data, cursor.Offset)
	if err != nil && !errors.Is(err, io.EOF) {
		return old, "unreadable", err
	}
	data = data[:n]
	emitted := 0
	for len(data) > 0 {
		if ctx.Err() != nil {
			return checkpoint("backlog", ctx.Err())
		}
		if emitted >= 128 {
			return checkpoint("backlog", nil)
		}
		line, rest, complete := bytes.Cut(data, []byte{'\n'})
		if !complete {
			if cursor.Skipping {
				cursor.Offset += int64(len(data))
				return checkpoint("backlog", nil)
			}
			if len(data) < codexTailLimit {
				if cursor.Offset+int64(len(data)) < st.Size() {
					return checkpoint("backlog", nil)
				}
				return checkpoint("incomplete", nil)
			}
			cursor.Offset += int64(len(data))
			cursor.Skipping = true
			return checkpoint("backlog", nil)
		}
		if cursor.Skipping {
			cursor.Skipping = false
		} else if a, ok := codexDesktopActivityFrom(line, &cursor, sessionID, admits); ok && cursor.Admitted {
			if err := emit(a); err != nil {
				return checkpoint("append_failed", err)
			}
			emitted++
		}
		cursor.Offset += int64(len(line) + 1)
		data = rest
	}
	if cursor.Offset < st.Size() {
		return checkpoint("backlog", nil)
	}
	return checkpoint("caught_up", nil)
}

func codexDesktopActivityFrom(line []byte, cursor *desktopCursor, sessionID string, admits func(string) bool) (desktopActivity, bool) {
	var rec struct {
		Timestamp time.Time `json:"timestamp"`
		Type      string    `json:"type"`
		Payload   struct {
			Type             string `json:"type"`
			TurnID           string `json:"turn_id"`
			Model            string `json:"model"`
			TraceID          string `json:"trace_id"`
			Trigger          string `json:"trigger"`
			Reason           string `json:"reason"`
			Auto             *bool  `json:"auto"`
			PreTokens        int64  `json:"pre_tokens"`
			TokensBefore     int64  `json:"tokens_before"`
			PostTokens       int64  `json:"post_tokens"`
			TokensAfter      int64  `json:"tokens_after"`
			ContextWindow    int64  `json:"model_context_window"`
			AutoCompactLimit int64  `json:"model_auto_compact_token_limit"`
			StartedAtMs      int64  `json:"started_at_ms"`
			CompletedAtMs    int64  `json:"completed_at_ms"`
			Info             *struct {
				ModelContextWindow int64 `json:"model_context_window"`
				AutoCompactLimit   int64 `json:"model_auto_compact_token_limit"`
			} `json:"info"`
			Item struct {
				Type       string `json:"type"`
				Kind       string `json:"kind"`
				ID         string `json:"id"`
				Query      string `json:"query"`
				Trigger    string `json:"trigger"`
				PreTokens  int64  `json:"pre_tokens"`
				PostTokens int64  `json:"post_tokens"`
			} `json:"item"`
			turnFields
		} `json:"payload"`
	}
	if json.Unmarshal(line, &rec) != nil {
		return desktopActivity{}, false
	}
	cursor.track(admits, rec.Type, rec.Payload.Type, rec.Payload.turnFields)
	if rec.Payload.ContextWindow > 0 {
		cursor.ContextWindow = rec.Payload.ContextWindow
	}
	if rec.Payload.AutoCompactLimit > 0 {
		cursor.CompactionThreshold = rec.Payload.AutoCompactLimit
	}
	if rec.Payload.Info != nil {
		if rec.Payload.Info.ModelContextWindow > 0 {
			cursor.ContextWindow = rec.Payload.Info.ModelContextWindow
		}
		if rec.Payload.Info.AutoCompactLimit > 0 {
			cursor.CompactionThreshold = rec.Payload.Info.AutoCompactLimit
		}
	}
	if rec.Type == "turn_context" {
		if hookrun.EvidenceLabel.MatchString(rec.Payload.TurnID) {
			if cursor.TurnID != rec.Payload.TurnID {
				cursor.TraceID = ""
				cursor.CompactedInTurn = false
			}
			cursor.TurnID = rec.Payload.TurnID
		} else {
			cursor.CompactedInTurn = false
		}
		if hookrun.EvidenceLabel.MatchString(rec.Payload.Model) {
			cursor.Model = rec.Payload.Model
		}
		return desktopActivity{}, false
	}
	if rec.Payload.TurnID != "" && hookrun.EvidenceLabel.MatchString(rec.Payload.TurnID) {
		if cursor.TurnID != rec.Payload.TurnID {
			cursor.TraceID = ""
			cursor.CompactedInTurn = false
		}
		cursor.TurnID = rec.Payload.TurnID
	}
	if rec.Type == "event_msg" && (rec.Payload.Type == "task_started" || rec.Payload.Type == "user_message") {
		cursor.CompactedInTurn = false
		if rec.Payload.Type == "task_started" && hookrun.EvidenceLabel.MatchString(rec.Payload.TraceID) {
			cursor.TraceID = rec.Payload.TraceID
		}
		return desktopActivity{}, false
	}
	a := desktopActivity{
		TurnID: cursor.TurnID, TraceID: cursor.TraceID, Model: cursor.Model,
		ContextWindow: cursor.ContextWindow, CompactionThreshold: cursor.CompactionThreshold,
		At: rec.Timestamp, Cwd: cursor.Cwd,
	}
	switch {
	case rec.Type == "event_msg" && rec.Payload.Type == "item_completed" && rec.Payload.Item.Type == "Extension":
		a.Kind, a.ID = "tool", rec.Payload.Item.ID
		a.ToolName, a.Input = "Extension:"+rec.Payload.Item.Kind, rec.Payload.Item.Query
		a.StartedAt, a.DurationMs, a.HasDuration = codexItemTiming(rec.Payload.StartedAtMs, rec.Payload.CompletedAtMs)
	case rec.Type == "event_msg" && rec.Payload.Type == "item_completed" && rec.Payload.Item.Type == "ContextCompaction":
		if cursor.CompactedInTurn || (cursor.TurnID != "" && cursor.CompactedTurn == cursor.TurnID) {
			return desktopActivity{}, false
		}
		cursor.CompactedTurn = cursor.TurnID
		cursor.CompactedInTurn = true
		a.Kind, a.ID = "compaction", rec.Payload.Item.ID
		a.Trigger = contexttelemetry.NormalizeCompactionTrigger(cmp.Or(rec.Payload.Item.Trigger, rec.Payload.Trigger, rec.Payload.Reason), rec.Payload.Auto)
		a.PreTokens = cmp.Or(rec.Payload.Item.PreTokens, rec.Payload.PreTokens, rec.Payload.TokensBefore)
		a.PostTokens = cmp.Or(rec.Payload.Item.PostTokens, rec.Payload.PostTokens, rec.Payload.TokensAfter)
		a.StartedAt, a.DurationMs, a.HasDuration = codexItemTiming(rec.Payload.StartedAtMs, rec.Payload.CompletedAtMs)
	case rec.Type == "event_msg" && rec.Payload.Type == "context_compacted":
		if cursor.CompactedInTurn || (cursor.TurnID != "" && cursor.CompactedTurn == cursor.TurnID) {
			return desktopActivity{}, false
		}
		cursor.CompactedTurn = cursor.TurnID
		cursor.CompactedInTurn = true
		a.Kind = "compaction"
		a.Trigger = contexttelemetry.NormalizeCompactionTrigger(cmp.Or(rec.Payload.Trigger, rec.Payload.Reason), rec.Payload.Auto)
		a.PreTokens = cmp.Or(rec.Payload.PreTokens, rec.Payload.TokensBefore)
		a.PostTokens = cmp.Or(rec.Payload.PostTokens, rec.Payload.TokensAfter)
	default:
		return desktopActivity{}, false
	}
	if a.ID == "" {
		a.ID = fundingHash(sessionID + cursor.Identity + fmt.Sprint(cursor.Offset))
	}
	return a, true
}

func codexItemTiming(start, end int64) (time.Time, int64, bool) {
	if start <= 0 || end < start {
		return time.Time{}, 0, false
	}
	return time.UnixMilli(start).UTC(), end - start, true
}
