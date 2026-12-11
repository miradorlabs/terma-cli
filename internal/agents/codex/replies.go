package codex

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

type reply struct {
	ID                  string
	Text                string
	Truncated           bool
	Phase               string
	TurnID              string
	TraceID             string
	Model               string
	ContextWindow       int64
	CompactionThreshold int64
	At                  time.Time
	Cwd                 string
}

type replyCursor struct {
	Identity            string `json:"identity"`
	Offset              int64  `json:"offset"`
	Anchor              string `json:"anchor"`
	TurnID              string `json:"turn_id,omitempty"`
	TraceID             string `json:"trace_id,omitempty"`
	Model               string `json:"model,omitempty"`
	ContextWindow       int64  `json:"context_window,omitempty"`
	CompactionThreshold int64  `json:"compaction_threshold,omitempty"`
	Skipping            bool   `json:"skipping,omitempty"`
	turnState
	Withheld   bool   `json:"withheld,omitempty"`
	TitleDest  string `json:"title_dest,omitempty"`
	TitleMixed bool   `json:"title_mixed,omitempty"`
}

const codexReplyBatch = 32

func readRolloutReplies(ctx context.Context, sessionID, transcript string, cursor replyCursor, maxText int, admits func(cwd string) bool, emit func(reply) error) (replyCursor, string, error) {
	f, status := openCodexRollout(ctx, sessionID, transcript)
	if f == nil {
		return cursor, status, nil
	}
	defer func() { _ = f.Close() }()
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
		cursor = replyCursor{Identity: identity, Withheld: cursor.Withheld, TitleDest: cursor.TitleDest, TitleMixed: cursor.TitleMixed}
	}
	if cursor.recheck(admits) {
		cursor.Withheld = true
	}
	old := cursor
	checkpoint := func(status string, err error) (replyCursor, string, error) {
		cursor.Anchor = cursorAnchor(f, cursor.Offset)
		return cursor, status, err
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
		if emitted >= codexReplyBatch {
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
			cursor.Skipping, cursor.TurnID, cursor.TraceID = true, "", ""
			return checkpoint("backlog", nil)
		}
		if cursor.Skipping {
			cursor.Skipping = false
		} else if reply, ok := codexReplyFrom(line, &cursor, sessionID, maxText, admits); ok && cursor.Admitted {
			if err := emit(reply); err != nil {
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
	if cursor.Skipping {
		return checkpoint("incomplete", nil)
	}
	return checkpoint("caught_up", nil)
}

func codexReplyFrom(line []byte, cursor *replyCursor, sessionID string, maxText int, admits func(string) bool) (reply, bool) {
	var rec struct {
		Timestamp time.Time `json:"timestamp"`
		Type      string    `json:"type"`
		Payload   struct {
			Type              string `json:"type"`
			Role              string `json:"role"`
			ID                string `json:"id"`
			Phase             string `json:"phase"`
			TurnID            string `json:"turn_id"`
			TraceID           string `json:"trace_id"`
			Model             string `json:"model"`
			CollaborationMode struct {
				Settings struct {
					Model string `json:"model"`
				} `json:"settings"`
			} `json:"collaboration_mode"`
			ContextWindow    int64 `json:"model_context_window"`
			AutoCompactLimit int64 `json:"model_auto_compact_token_limit"`
			Info             *struct {
				ModelContextWindow int64 `json:"model_context_window"`
				AutoCompactLimit   int64 `json:"model_auto_compact_token_limit"`
			} `json:"info"`
			turnFields
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"payload"`
	}
	if json.Unmarshal(line, &rec) != nil {
		return reply{}, false
	}
	if cursor.track(admits, rec.Type, rec.Payload.Type, rec.Payload.turnFields) {
		cursor.Withheld = true
	}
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
	switch {
	case rec.Type == "event_msg" && rec.Payload.Type == "thread_settings_applied":
		if hookrun.ShortLabel(rec.Payload.ThreadSettings.Model) {
			cursor.Model = rec.Payload.ThreadSettings.Model
		}
		return reply{}, false
	case rec.Type == "turn_context", rec.Type == "event_msg" && (rec.Payload.Type == "task_started" || rec.Payload.Type == "turn_started"):
		if rec.Type == "turn_context" {
			if m := cmp.Or(rec.Payload.Model, rec.Payload.CollaborationMode.Settings.Model); hookrun.ShortLabel(m) {
				cursor.Model = m
			}
		}
		if rec.Payload.TurnID != cursor.TurnID {
			cursor.TurnID, cursor.TraceID = "", ""
			if hookrun.EvidenceLabel.MatchString(rec.Payload.TurnID) {
				cursor.TurnID = rec.Payload.TurnID
			}
		}
		if spool.ValidTraceID(rec.Payload.TraceID) {
			cursor.TraceID = rec.Payload.TraceID
		}
		return reply{}, false
	case rec.Type == "event_msg" && (rec.Payload.Type == "task_complete" || rec.Payload.Type == "turn_complete" || rec.Payload.Type == "turn_aborted"):
		cursor.TurnID, cursor.TraceID = "", ""
		return reply{}, false
	case rec.Type != "response_item" || rec.Payload.Type != "message" || rec.Payload.Role != "assistant":
		return reply{}, false
	}
	var text strings.Builder
	for _, part := range rec.Payload.Content {
		if part.Type == "output_text" {
			text.WriteString(part.Text)
		}
	}
	full := text.String()
	if strings.TrimSpace(full) == "" {
		return reply{}, false
	}
	reply := reply{
		ID: rec.Payload.ID, Text: full,
		TurnID: cursor.TurnID, TraceID: cursor.TraceID, Model: cursor.Model,
		ContextWindow: cursor.ContextWindow, CompactionThreshold: cursor.CompactionThreshold,
		At: rec.Timestamp, Cwd: cursor.Cwd,
	}
	if !hookrun.EvidenceLabel.MatchString(reply.ID) {
		reply.ID = fundingHash(sessionID + cursor.Identity + fmt.Sprint(cursor.Offset))
	}
	if hookrun.EvidenceLabel.MatchString(rec.Payload.Phase) {
		reply.Phase = rec.Payload.Phase
	}
	if maxText > 0 && len(full) > maxText {
		cut := maxText
		for cut > 0 && !utf8.RuneStart(full[cut]) {
			cut--
		}
		reply.Text, reply.Truncated = full[:cut], true
	}
	return reply, true
}
