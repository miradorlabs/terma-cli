//go:build !windows

package opencode

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io/fs"
	"strings"
)

type v1Message struct {
	Role                  string          `json:"role"`
	ParentID              string          `json:"parentID"`
	ModelID               string          `json:"modelID"`
	ProviderID            string          `json:"providerID"`
	Mode                  string          `json:"mode"`
	Agent                 json.RawMessage `json:"agent"`
	Summary               json.RawMessage `json:"summary"`
	Finish                string          `json:"finish"`
	Cost                  *float64        `json:"cost"`
	Tokens                *ocTokens       `json:"tokens"`
	Time                  *msTime         `json:"time"`
	ContextWindow         *float64        `json:"contextWindow"`
	ContextWindowSnake    *float64        `json:"context_window"`
	CompactionThreshold   *float64        `json:"compactionThreshold"`
	CompactionThreshSnake *float64        `json:"compaction_threshold"`
	PreTokens             *float64        `json:"preTokens"`
	PreTokensSnake        *float64        `json:"pre_tokens"`
	TokensBefore          *float64        `json:"tokensBefore"`
	TokensBeforeSnake     *float64        `json:"tokens_before"`
	PostTokens            *float64        `json:"postTokens"`
	PostTokensSnake       *float64        `json:"post_tokens"`
	TokensAfter           *float64        `json:"tokensAfter"`
	TokensAfterSnake      *float64        `json:"tokens_after"`
	Path                  *struct {
		Cwd string `json:"cwd"`
	} `json:"path"`
	Model *struct {
		ModelID             string   `json:"modelID"`
		ProviderID          string   `json:"providerID"`
		ID                  string   `json:"id"`
		ContextWindow       *float64 `json:"contextWindow"`
		ContextWindowSnake  *float64 `json:"context_window"`
		CompactionThreshold *float64 `json:"compactionThreshold"`
		Limit               *struct {
			Context    *float64 `json:"context"`
			Compaction *float64 `json:"compaction"`
		} `json:"limit"`
	} `json:"model"`
	Error *struct {
		Name string `json:"name"`
		Type string `json:"type"`
		Data *struct {
			Message *string `json:"message"`
		} `json:"data"`
		Message *string `json:"message"`
	} `json:"error"`
}

func (m *v1Message) contextMeta() (int64, int64) {
	var win, thresh int64
	if m.Model != nil {
		if m.Model.Limit != nil {
			win = positiveInt64(m.Model.Limit.Context)
			thresh = positiveInt64(m.Model.Limit.Compaction)
		}
		win = cmp.Or(win, positiveInt64(m.Model.ContextWindow), positiveInt64(m.Model.ContextWindowSnake))
		thresh = cmp.Or(thresh, positiveInt64(m.Model.CompactionThreshold))
	}
	win = cmp.Or(win, positiveInt64(m.ContextWindow), positiveInt64(m.ContextWindowSnake))
	thresh = cmp.Or(thresh, positiveInt64(m.CompactionThreshold), positiveInt64(m.CompactionThreshSnake))
	return win, thresh
}

func (m *v1Message) cwd() string {
	if m.Path == nil {
		return ""
	}
	return m.Path.Cwd
}

func (m *v1Message) summary() bool { return string(m.Summary) == "true" }

func (m *v1Message) failure() *ocError {
	if m.Error == nil {
		return nil
	}
	kind := cmp.Or(m.Error.Name, m.Error.Type)
	msg := kind
	switch {
	case m.Error.Data != nil && m.Error.Data.Message != nil:
		msg = *m.Error.Data.Message
	case m.Error.Message != nil:
		msg = *m.Error.Message
	}
	return &ocError{kind: kind, message: msg}
}

type v1Part struct {
	Type              string           `json:"type"`
	Text              string           `json:"text"`
	Synthetic         bool             `json:"synthetic"`
	Auto              bool             `json:"auto"`
	CallID            string           `json:"callID"`
	Tool              string           `json:"tool"`
	State             lenientToolState `json:"state"`
	PreTokens         *float64         `json:"preTokens"`
	PreTokensSnake    *float64         `json:"pre_tokens"`
	TokensBefore      *float64         `json:"tokensBefore"`
	TokensBeforeSnake *float64         `json:"tokens_before"`
	PostTokens        *float64         `json:"postTokens"`
	PostTokensSnake   *float64         `json:"post_tokens"`
	TokensAfter       *float64         `json:"tokensAfter"`
	TokensAfterSnake  *float64         `json:"tokens_after"`
}

type v1CompactionInfo struct {
	reason     string
	preTokens  int64
	postTokens int64
}

type sessionRow struct {
	id, parentID, directory, title, version, forkSessionID, forkBoundary string
	created, updated                                                     int64
}

type msgRow struct {
	id, kind         string
	seq              int64
	created, updated int64
	data             []byte
}

type partRow struct {
	id               string
	created, updated int64
	part             v1Part
}

func loadV1(ctx context.Context, tx *sql.Tx, id string) (sessionRow, []msgRow, error) {
	var s sessionRow
	err := tx.QueryRowContext(ctx, `SELECT id, COALESCE(parent_id,''), COALESCE(directory,''), COALESCE(title,''), COALESCE(version,''), time_created, time_updated FROM session WHERE id = ?`, id).
		Scan(&s.id, &s.parentID, &s.directory, &s.title, &s.version, &s.created, &s.updated)
	if errors.Is(err, sql.ErrNoRows) {
		return s, nil, fs.ErrNotExist
	}
	if err != nil {
		return s, nil, err
	}
	msgs, err := queryMsgs(ctx, tx, `SELECT id, '', 0, time_created, time_updated, data FROM message WHERE session_id = ? ORDER BY time_created, id`, id)
	return s, msgs, err
}

func loadV1Parts(ctx context.Context, tx *sql.Tx, id string, decoded []v1Decoded, scanOnly bool) (map[string][]partRow, error) {
	roles := make(map[string]string, len(decoded))
	for _, d := range decoded {
		if !d.copied {
			roles[d.row.id] = d.msg.Role
		}
	}
	rows, err := tx.QueryContext(ctx, `SELECT id, message_id, time_created, time_updated, data FROM part WHERE session_id = ? ORDER BY message_id, id`, id)
	if err != nil {
		return nil, err
	}
	parts := map[string][]partRow{}
	for rows.Next() {
		var p partRow
		var msgID string
		var data sql.RawBytes
		if err := rows.Scan(&p.id, &msgID, &p.created, &p.updated, &data); err != nil {
			_ = rows.Close()
			return nil, err
		}
		role := roles[msgID]
		if role != "user" && role != "assistant" {
			continue
		}
		if json.Unmarshal(data, &p.part) != nil {
			noteInvalid(ctx)
			p.part = v1Part{}
		} else if p.part.Type == "" || p.part.Type == "tool" && p.part.State.v == nil {
			noteInvalid(ctx)
		}
		if scanOnly && role == "assistant" {
			p.part.Text = ""
		}
		parts[msgID] = append(parts[msgID], p)
	}
	return parts, closeRows(rows)
}

func queryMsgs(ctx context.Context, tx *sql.Tx, q, id string) ([]msgRow, error) {
	rows, err := tx.QueryContext(ctx, q, id)
	if err != nil {
		return nil, err
	}
	var out []msgRow
	for rows.Next() {
		var m msgRow
		if err := rows.Scan(&m.id, &m.kind, &m.seq, &m.created, &m.updated, &m.data); err != nil {
			_ = rows.Close()
			return nil, err
		}

		out = append(out, m)
	}
	return out, closeRows(rows)
}

type v1Decoded struct {
	row    msgRow
	msg    v1Message
	copied bool
}

func decodeV1(ctx context.Context, s sessionRow, msgs []msgRow) []v1Decoded {
	out := make([]v1Decoded, 0, len(msgs))
	for _, r := range msgs {
		var m v1Message
		if json.Unmarshal(r.data, &m) != nil {
			noteInvalid(ctx)
			continue
		}
		if m.Role == "" {
			noteInvalid(ctx)
		}
		created := minPos(r.created, m.Time.get(func(t *msTime) *float64 { return t.Created }))
		out = append(out, v1Decoded{row: r, msg: m, copied: created > 0 && created < s.created})
	}
	return out
}

func surviving(decoded []v1Decoded, survivors map[string]bool) []v1Decoded {
	last := -1
	for i, d := range decoded {
		if survivors[d.row.id] {
			last = i
		}
	}
	var kept []v1Decoded
	for i, d := range decoded {
		if i <= last || d.msg.summary() && survivors[d.msg.ParentID] {
			kept = append(kept, d)
		}
	}
	return kept
}

func legacyMsgsOf(decoded []v1Decoded) []legacyMsg {
	var out []legacyMsg
	for _, d := range decoded {
		if d.copied {
			continue
		}
		out = append(out, legacyMsg{id: d.row.id, role: d.msg.Role, parentID: d.msg.ParentID, cwd: d.msg.cwd()})
	}
	return out
}

func readV1SessionTx(ctx context.Context, tx *sql.Tx, id string, survivors map[string]bool, scanOnly bool) (*ocSession, error) {
	s, msgs, err := loadV1(ctx, tx, id)
	if err != nil {
		return nil, err
	}
	decoded := decodeV1(ctx, s, msgs)
	legacy := resolveLegacyCwds(s.directory, legacyMsgsOf(decoded))
	if survivors != nil {
		decoded = surviving(decoded, survivors)
	}
	parts, err := loadV1Parts(ctx, tx, id, decoded, scanOnly)
	if err != nil {
		return nil, err
	}
	out := &ocSession{id: s.id, parentID: s.parentID, version: s.version, title: s.title}
	copied := 0
	prompts := map[string]bool{}
	compactions := map[string]v1CompactionInfo{}
	for i := range decoded {
		d := &decoded[i]
		if d.copied {
			copied++
			continue
		}
		if d.msg.Role == "user" {
			prompts[d.row.id] = true
			for _, p := range parts[d.row.id] {
				if vp := p.part; vp.Type == "compaction" {
					compactions[d.row.id] = v1CompactionInfo{
						reason:     map[bool]string{true: "auto", false: "manual"}[vp.Auto],
						preTokens:  cmp.Or(positiveInt64(vp.PreTokens), positiveInt64(vp.PreTokensSnake), positiveInt64(vp.TokensBefore), positiveInt64(vp.TokensBeforeSnake)),
						postTokens: cmp.Or(positiveInt64(vp.PostTokens), positiveInt64(vp.PostTokensSnake), positiveInt64(vp.TokensAfter), positiveInt64(vp.TokensAfterSnake)),
					}
				}
			}
		}
	}
	lastPrompt := ""
	for i := range decoded {
		d := &decoded[i]
		if d.copied {
			continue
		}
		cwd := legacy.cwdOf[d.row.id]
		switch d.msg.Role {
		case "user":
			pr, ok := v1Prompt(s, d, parts[d.row.id])
			if !ok || cwd == "" {
				continue
			}
			lastPrompt = d.row.id
			out.events = append(out.events, ocEvent{kind: evPrompt, cwd: cwd, prompt: pr})
		case "assistant":
			if cwd == "" {
				continue
			}
			turn := d.msg.ParentID
			if !prompts[turn] {
				turn = cmp.Or(lastPrompt, turn)
			}
			ci := compactions[d.msg.ParentID]
			stepped := false
			var texts []string
			var tools []*ocTool
			for _, p := range parts[d.row.id] {
				switch vp := p.part; vp.Type {
				case "step-start", "step-finish":
					stepped = true
				case "text":
					if vp.Text != "" {
						texts = append(texts, vp.Text)
					}
				case "tool":
					if t := v1ToolDecoded(s, d, &p, turn, cwd, scanOnly); t != nil {
						tools = append(tools, t)
					}
				}
			}
			if c := v1Call(s, d, stepped, texts, turn, ci); c != nil {
				out.events = append(out.events, ocEvent{kind: evCall, cwd: cwd, call: c})
			}
			for _, t := range tools {
				out.events = append(out.events, ocEvent{kind: evTool, cwd: cwd, tool: t})
			}
		}
	}
	out.suppressTitle = copied > 0 || legacy.multi
	return out, nil
}

func v1Prompt(s sessionRow, d *v1Decoded, parts []partRow) (*ocPrompt, bool) {
	if len(parts) == 0 {
		return nil, false
	}
	var texts []string
	for _, p := range parts {
		vp := p.part
		if vp.Type == "compaction" {
			return nil, false
		}
		if vp.Type == "text" && !vp.Synthetic {
			texts = append(texts, vp.Text)
		}
	}
	win, thresh := d.msg.contextMeta()
	pr := &ocPrompt{
		msgID: d.row.id, text: strings.Join(texts, "\n"), agent: jsonString(d.msg.Agent),
		contextWindow: win, compactionThreshold: thresh,
	}
	if d.msg.Model != nil {
		pr.model, pr.provider = cmp.Or(d.msg.Model.ModelID, d.msg.Model.ID), d.msg.Model.ProviderID
	}
	pr.ms = cmp.Or(d.msg.Time.get(func(t *msTime) *float64 { return t.Created }), d.row.created, s.created, 1)
	return pr, true
}

func v1Call(s sessionRow, d *v1Decoded, stepped bool, texts []string, turn string, ci v1CompactionInfo) *ocCall {
	m := &d.msg
	completed := m.Time.get(func(t *msTime) *float64 { return t.Completed })
	failure := m.failure()
	if completed <= 0 && failure == nil {
		return nil
	}
	if failure == nil && !stepped && !usageAny(m.Tokens, m.Cost) {
		return nil
	}
	start := cmp.Or(m.Time.get(func(t *msTime) *float64 { return t.Created }), d.row.created, s.created, 1)
	win, thresh := m.contextMeta()
	c := &ocCall{
		id: d.row.id, msgID: d.row.id, turn: turn,
		model: m.ModelID, provider: m.ProviderID, agent: cmp.Or(m.Mode, jsonString(m.Agent)),
		finish: m.Finish, text: strings.Join(texts, "\n\n"),
		startMs: start, endMs: max(start, cmp.Or(completed, d.row.updated, start)),
		contextWindow: win, compactionThreshold: thresh,
		tokens: m.Tokens, cost: m.Cost, err: failure,
	}
	if m.summary() {
		c.kind, c.turn, c.compactionReason = "compaction", "", ci.reason
		c.preTokens = cmp.Or(ci.preTokens, positiveInt64(m.PreTokens), positiveInt64(m.PreTokensSnake), positiveInt64(m.TokensBefore), positiveInt64(m.TokensBeforeSnake))
		c.postTokens = cmp.Or(ci.postTokens, positiveInt64(m.PostTokens), positiveInt64(m.PostTokensSnake), positiveInt64(m.TokensAfter), positiveInt64(m.TokensAfterSnake))
	}
	return c
}

type toolState struct {
	Status   string          `json:"status"`
	Input    json.RawMessage `json:"input"`
	Output   json.RawMessage `json:"output"`
	Content  json.RawMessage `json:"content"`
	Error    json.RawMessage `json:"error"`
	Title    string          `json:"title"`
	Metadata json.RawMessage `json:"metadata"`
	Time     *msTime         `json:"time"`
}

func v1ToolDecoded(s sessionRow, d *v1Decoded, p *partRow, turn, cwd string, scanOnly bool) *ocTool {
	vp := &p.part
	if vp.Type != "tool" || vp.State.v == nil {
		return nil
	}
	st := *vp.State.v
	callID := cmp.Or(vp.CallID, p.id)
	if callID == "" || st.Status != "completed" && st.Status != "error" {
		return nil
	}
	end := st.Time.get(func(t *msTime) *float64 { return t.End })
	if end > 0 && end < s.created {
		return nil
	}
	t := buildTool(st, d.row.id, callID, vp.Tool, turn, cwd, scanOnly)
	t.startMs = cmp.Or(st.Time.get(func(t *msTime) *float64 { return t.Start }), st.Time.get(func(t *msTime) *float64 { return t.Created }), p.created, d.row.created, s.created, 1)
	t.endMs = max(t.startMs, cmp.Or(end, st.Time.get(func(t *msTime) *float64 { return t.Completed }), p.updated, d.row.updated, t.startMs))
	return t
}
