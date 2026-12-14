//go:build !windows

package opencode

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io/fs"
	"math"
	"slices"
	"strings"
)

type v2Model struct {
	ID                  string   `json:"id"`
	ModelID             string   `json:"modelID"`
	ProviderID          string   `json:"providerID"`
	ContextWindow       *float64 `json:"contextWindow"`
	ContextWindowSnake  *float64 `json:"context_window"`
	CompactionThreshold *float64 `json:"compactionThreshold"`
	Limit               *struct {
		Context    *float64 `json:"context"`
		Compaction *float64 `json:"compaction"`
	} `json:"limit"`
}

type v2Message struct {
	Text                  string          `json:"text"`
	Content               json.RawMessage `json:"content"`
	Agent                 json.RawMessage `json:"agent"`
	Mode                  string          `json:"mode"`
	Model                 json.RawMessage `json:"model"`
	ModelID               string          `json:"modelID"`
	ProviderID            string          `json:"providerID"`
	Finish                string          `json:"finish"`
	Cost                  *float64        `json:"cost"`
	Tokens                *ocTokens       `json:"tokens"`
	Error                 json.RawMessage `json:"error"`
	Time                  *msTime         `json:"time"`
	Status                string          `json:"status"`
	Reason                string          `json:"reason"`
	Summary               json.RawMessage `json:"summary"`
	InputID               string          `json:"inputID"`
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
	Location              *struct {
		Directory string `json:"directory"`
	} `json:"location"`
	Previous *struct {
		Location *struct {
			Directory string `json:"directory"`
		} `json:"location"`
	} `json:"previous"`
}

func (m *v2Message) model() (string, string) {
	var ref v2Model
	if json.Unmarshal(m.Model, &ref) == nil {
		return cmp.Or(ref.ID, ref.ModelID, m.ModelID), cmp.Or(ref.ProviderID, m.ProviderID)
	}
	return m.ModelID, m.ProviderID
}

func (m *v2Message) contextMeta() (int64, int64) {
	var win, thresh int64
	var ref v2Model
	if json.Unmarshal(m.Model, &ref) == nil {
		if ref.Limit != nil {
			win = positiveInt64(ref.Limit.Context)
			thresh = positiveInt64(ref.Limit.Compaction)
		}
		win = cmp.Or(win, positiveInt64(ref.ContextWindow), positiveInt64(ref.ContextWindowSnake))
		thresh = cmp.Or(thresh, positiveInt64(ref.CompactionThreshold))
	}
	win = cmp.Or(win, positiveInt64(m.ContextWindow), positiveInt64(m.ContextWindowSnake))
	thresh = cmp.Or(thresh, positiveInt64(m.CompactionThreshold), positiveInt64(m.CompactionThreshSnake))
	return win, thresh
}

func (m *v2Message) failure() *ocError {
	if len(m.Error) == 0 || string(m.Error) == "null" {
		return nil
	}
	var e struct {
		Type    string  `json:"type"`
		Name    string  `json:"name"`
		Message *string `json:"message"`
		Data    *struct {
			Message *string `json:"message"`
		} `json:"data"`
	}
	if json.Unmarshal(m.Error, &e) != nil {
		var s string
		if json.Unmarshal(m.Error, &s) != nil {
			return nil
		}
		return &ocError{kind: "error", message: s}
	}
	kind := cmp.Or(e.Type, e.Name)
	msg := kind
	switch {
	case e.Message != nil:
		msg = *e.Message
	case e.Data != nil && e.Data.Message != nil:
		msg = *e.Data.Message
	}
	return &ocError{kind: kind, message: msg}
}

type v2Item struct {
	Type   string           `json:"type"`
	Text   string           `json:"text"`
	ID     string           `json:"id"`
	CallID string           `json:"callID"`
	Name   string           `json:"name"`
	Tool   string           `json:"tool"`
	State  lenientToolState `json:"state"`
	Time   *msTime          `json:"time"`

	created, updated int64
}

type v2Switch struct {
	seq       int64
	dir, prev string
}

type v2Read struct {
	s        sessionRow
	switches []v2Switch
}

func loadV2(ctx context.Context, tx *sql.Tx, schema dbSchema, id string) (sessionRow, []msgRow, map[string][]v2Item, error) {
	var s sessionRow
	q := `SELECT id, COALESCE(parent_id,''), COALESCE(directory,''), COALESCE(title,''), COALESCE(version,''), time_created, time_updated, ` +
		optionalText(schema, "session_v2", "fork_session_id") + `, ` + optionalText(schema, "session_v2", "fork_boundary") +
		` FROM session_v2 WHERE id = ?`
	err := tx.QueryRowContext(ctx, q, id).Scan(&s.id, &s.parentID, &s.directory, &s.title, &s.version, &s.created, &s.updated, &s.forkSessionID, &s.forkBoundary)
	if errors.Is(err, sql.ErrNoRows) {
		return s, nil, nil, fs.ErrNotExist
	}
	if err != nil {
		return s, nil, nil, err
	}
	seq, order := "0", "time_created, id"
	if schema.col("session_message", "seq") {
		seq, order = "seq", "seq, time_created, id"
	}
	msgs, err := queryMsgs(ctx, tx, `SELECT id, type, `+seq+`, time_created, time_updated, data FROM session_message WHERE session_id = ? ORDER BY `+order, id)
	if err != nil {
		return s, nil, nil, err
	}
	if !schema.col("session_message", "seq") {
		for i := range msgs {
			msgs[i].seq = int64(i + 1)
		}
	}
	items := map[string][]v2Item{}
	if !schema.has("session_part") {
		return s, msgs, items, nil
	}
	where := `session_id = ?`
	if !schema.col("session_part", "session_id") {
		where = `message_id IN (SELECT id FROM session_message WHERE session_id = ?)`
	}
	rows, err := tx.QueryContext(ctx, `SELECT message_id, type, `+optionalText(schema, "session_part", "call_id")+`, time_created, time_updated, data FROM session_part WHERE `+where+` ORDER BY message_id, ordinal`, id)
	if err != nil {
		return s, nil, nil, err
	}
	for rows.Next() {
		var (
			msgID, kind, callID string
			created, updated    int64
			data                []byte
		)
		if err := rows.Scan(&msgID, &kind, &callID, &created, &updated, &data); err != nil {
			_ = rows.Close()
			return s, nil, nil, err
		}
		var it v2Item
		if json.Unmarshal(data, &it) != nil {
			noteInvalid(ctx)
			continue
		}
		if string(data) == "null" {
			noteInvalid(ctx)
		}
		it.Type, it.ID = cmp.Or(it.Type, kind), cmp.Or(it.ID, callID)
		it.created, it.updated = created, updated
		items[msgID] = append(items[msgID], it)
	}
	return s, msgs, items, closeRows(rows)
}

func optionalText(schema dbSchema, table, column string) string {
	if schema.col(table, column) {
		return "COALESCE(" + column + ",'')"
	}
	return "''"
}

func (r *v2Read) cwdOf(m msgRow) string {
	if len(r.switches) == 0 {
		return r.s.directory
	}
	for _, v := range slices.Backward(r.switches) {
		if v.seq < m.seq {
			return v.dir
		}
	}
	for _, sw := range r.switches {
		if sw.seq > m.seq {
			return sw.prev
		}
	}
	return ""
}

func forkBoundarySeq(s sessionRow, msgs []msgRow) (int64, bool) {
	bound, ok := int64(math.MinInt64), false
	var fb struct {
		Type      string `json:"type"`
		MessageID string `json:"messageID"`
	}
	_ = json.Unmarshal([]byte(s.forkBoundary), &fb)
	for _, m := range msgs {
		switch {
		case m.id == "msg_fork_notice_"+s.id:
			bound, ok = max(bound, m.seq), true
		case fb.MessageID != "" && m.id == fb.MessageID && fb.Type == "through":
			bound, ok = max(bound, m.seq), true
		case fb.MessageID != "" && m.id == fb.MessageID && fb.Type == "before":
			bound, ok = max(bound, m.seq-1), true
		}
	}
	return bound, ok
}

func readV2SessionTx(ctx context.Context, tx *sql.Tx, schema dbSchema, id string, migrated func(msgRow) bool, scanOnly bool) (*ocSession, error) {
	s, msgs, items, err := loadV2(ctx, tx, schema, id)
	if err != nil {
		return nil, err
	}
	if migrated != nil {
		msgs = slices.DeleteFunc(msgs, migrated)
	}
	r := &v2Read{s: s}
	decoded := make([]v2Message, len(msgs))
	for i, m := range msgs {
		if json.Unmarshal(m.data, &decoded[i]) != nil || string(m.data) == "null" {
			noteInvalid(ctx)
			decoded[i] = v2Message{}
		}
		if m.kind == "location-switched" {
			sw := v2Switch{seq: m.seq}
			if d := decoded[i]; d.Location != nil {
				sw.dir = d.Location.Directory
			}
			if d := decoded[i]; d.Previous != nil && d.Previous.Location != nil {
				sw.prev = d.Previous.Location.Directory
			}
			r.switches = append(r.switches, sw)
		}
	}
	bound, bounded := forkBoundarySeq(s, msgs)
	out := &ocSession{id: s.id, parentID: s.parentID, version: s.version, title: s.title}
	copied, turn := 0, ""
	for i, m := range msgs {
		d := &decoded[i]
		if m.kind == "location-switched" {
			turn = ""
			continue
		}
		created := minPos(m.created, d.Time.get(func(t *msTime) *float64 { return t.Created }))
		if bounded && m.seq <= bound || created > 0 && created < s.created {
			copied++
			continue
		}
		cwd := r.cwdOf(m)
		switch m.kind {
		case "system":
			if n := int64(len(cmp.Or(d.Text, joinTexts(d.Content, "\n", false)))); n > 0 {
				out.events = append(out.events, ocEvent{kind: evSystem, cwd: cwd, systemBytes: n})
			}
		case "user":
			if ctx.Value(lossObserver{}) != nil && d.Text == "" && len(d.Content) > 0 && json.Unmarshal(d.Content, new([]contentItem)) != nil {
				noteInvalid(ctx)
			}
			turn = ""
			if cwd != "" {
				turn = m.id
				out.events = append(out.events, ocEvent{kind: evPrompt, cwd: cwd, prompt: r.prompt(m, d)})
			}
		case "assistant":
			if cwd == "" {
				continue
			}
			content := items[m.id]
			if len(content) == 0 {
				if len(d.Content) > 0 && json.Unmarshal(d.Content, &content) != nil {
					noteInvalid(ctx)
				}
			}
			if c := r.assistant(m, d, content, turn, scanOnly); c != nil {
				out.events = append(out.events, ocEvent{kind: evCall, cwd: cwd, call: c})
			}
			for _, it := range content {
				if it.Type == "tool" && it.State.v == nil {
					noteInvalid(ctx)
				}
				if t := r.tool(m, it, turn, cwd, scanOnly); t != nil {
					out.events = append(out.events, ocEvent{kind: evTool, cwd: cwd, tool: t})
				}
			}
		case "compaction":
			if c := r.compaction(m, d, scanOnly); c != nil && cwd != "" {
				out.events = append(out.events, ocEvent{kind: evCall, cwd: cwd, call: c})
			}
		}
	}
	out.suppressTitle = copied > 0 || s.forkSessionID != "" || len(r.switches) > 0
	return out, nil
}

func (r *v2Read) prompt(m msgRow, d *v2Message) *ocPrompt {
	model, provider := d.model()
	win, thresh := d.contextMeta()
	return &ocPrompt{
		msgID: m.id, text: cmp.Or(d.Text, joinTexts(d.Content, "\n", false)),
		agent: jsonString(d.Agent), model: model, provider: provider,
		ms:                  cmp.Or(d.Time.get(func(t *msTime) *float64 { return t.Created }), m.created, r.s.created, 1),
		contextWindow:       win,
		compactionThreshold: thresh,
	}
}

func (r *v2Read) span(m msgRow, d *v2Message) (int64, int64) {
	start := cmp.Or(d.Time.get(func(t *msTime) *float64 { return t.Created }), m.created, r.s.created, 1)
	end := cmp.Or(d.Time.get(func(t *msTime) *float64 { return t.Completed }), m.updated, start)
	return start, max(start, end)
}

func (r *v2Read) assistant(m msgRow, d *v2Message, content []v2Item, turn string, scanOnly bool) *ocCall {
	failure := d.failure()
	completed := d.Time.get(func(t *msTime) *float64 { return t.Completed })
	if completed <= 0 && failure == nil && d.Finish == "" {
		return nil
	}
	var texts []string
	if !scanOnly {
		for _, it := range content {
			if it.Type == "text" && it.Text != "" {
				texts = append(texts, it.Text)
			}
		}
	}
	if failure == nil && len(content) == 0 && !usageAny(d.Tokens, d.Cost) {
		return nil
	}
	model, provider := d.model()
	start, end := r.span(m, d)
	win, thresh := d.contextMeta()
	c := &ocCall{
		id: m.id, msgID: m.id, turn: turn, model: model, provider: provider,
		agent: cmp.Or(d.Mode, jsonString(d.Agent)), finish: d.Finish,
		startMs: start, endMs: end,
		contextWindow: win, compactionThreshold: thresh,
		tokens: d.Tokens, cost: d.Cost, err: failure,
	}
	c.text = strings.Join(texts, "\n\n")
	return c
}

func (r *v2Read) compaction(m msgRow, d *v2Message, scanOnly bool) *ocCall {
	failure := d.failure()
	if d.Status != "completed" && d.Status != "failed" && failure == nil {
		return nil
	}
	model, provider := d.model()
	start, end := r.span(m, d)
	win, thresh := d.contextMeta()
	c := &ocCall{
		id: "compaction:" + cmp.Or(d.InputID, m.id), kind: "compaction", model: model, provider: provider,
		agent: jsonString(d.Agent), compactionReason: d.Reason,
		startMs: start, endMs: end,
		contextWindow: win, compactionThreshold: thresh,
		preTokens:  cmp.Or(positiveInt64(d.PreTokens), positiveInt64(d.PreTokensSnake), positiveInt64(d.TokensBefore), positiveInt64(d.TokensBeforeSnake)),
		postTokens: cmp.Or(positiveInt64(d.PostTokens), positiveInt64(d.PostTokensSnake), positiveInt64(d.TokensAfter), positiveInt64(d.TokensAfterSnake)),
		tokens:     d.Tokens, cost: d.Cost, err: failure,
	}
	if failure == nil && d.Status == "failed" {
		c.err = &ocError{kind: "error", message: "compaction failed"}
	}
	if c.err == nil && !scanOnly {
		var summary string
		_ = json.Unmarshal(d.Summary, &summary)
		c.text = cmp.Or(summary, d.Text)
	}
	return c
}

func (r *v2Read) tool(m msgRow, it v2Item, turn, cwd string, scanOnly bool) *ocTool {
	if it.Type != "tool" || it.State.v == nil {
		return nil
	}
	st := *it.State.v
	if st.Status != "completed" && st.Status != "error" {
		return nil
	}
	callID, name := cmp.Or(it.CallID, it.ID), cmp.Or(it.Name, it.Tool)
	if callID == "" {
		return nil
	}
	end := st.Time.get(func(t *msTime) *float64 { return t.End })
	if end > 0 && end < r.s.created {
		return nil
	}
	t := buildTool(st, m.id, callID, name, turn, cwd, scanOnly)
	t.startMs = cmp.Or(st.Time.get(func(t *msTime) *float64 { return t.Start }), it.Time.get(func(t *msTime) *float64 { return t.Ran }),
		st.Time.get(func(t *msTime) *float64 { return t.Created }), it.Time.get(func(t *msTime) *float64 { return t.Created }), it.created, m.created, r.s.created, 1)
	t.endMs = max(t.startMs, cmp.Or(end, st.Time.get(func(t *msTime) *float64 { return t.Completed }),
		it.Time.get(func(t *msTime) *float64 { return t.Completed }), it.updated, m.updated, t.startMs))
	return t
}
