package muse

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

const (
	museTool            = "muse"
	evidenceSource      = "muse_session_log"
	contentLimit        = 16 << 10
	argumentValueLimit  = 2 << 10
	defaultProvider     = "meta"
	defaultSubagentName = "subagent"
)

func baseAttrs() map[string]any {
	return map[string]any{semconv.GenAIMainAgentNameKey: museTool}
}

func evidenceAttrs() map[string]any {
	a := baseAttrs()
	a[semconv.TermaEvidenceSourceKey] = evidenceSource
	return a
}

func label(attrs map[string]any, key, v string) {
	if hookrun.ShortLabel(v) {
		attrs[key] = v
	}
}

func newEvent(name, sessionID string, e envelope, attrs map[string]any) spool.Event {
	return spool.Event{Name: name, SessionID: sessionID, Time: e.at(), Attrs: attrs}
}

func cutText(s string) (string, bool) {
	s = strings.ToValidUTF8(s, "�")
	if len(s) <= contentLimit {
		return s, false
	}
	return hookrun.TruncateBytes(s, contentLimit), true
}

func cutResult(s string) string {
	return cutMarked(strings.ToValidUTF8(s, "�"), contentLimit)
}

func cutMarked(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	keep := limit
	for range 4 {
		kept := hookrun.TruncateBytes(s, keep)
		marker := "…[" + strconv.Itoa(utf8.RuneCountInString(s[len(kept):])) + " chars]"
		if len(kept)+len(marker) <= limit {
			return kept + marker
		}
		keep = limit - len(marker)
	}
	return hookrun.TruncateBytes(s, max(limit-32, 0)) + "…"
}

func cutArguments(raw string) (any, bool) {
	var args map[string]any
	if raw == "" || json.Unmarshal([]byte(raw), &args) != nil || args == nil {
		return nil, false
	}
	b, err := marshalArguments(args)
	if err != nil {
		return nil, false
	}
	if len(b) <= contentLimit {
		return args, true
	}
	shortened, _ := shortenStrings(args).(map[string]any)
	if b, err = marshalArguments(shortened); err != nil {
		return nil, false
	}
	if len(b) <= contentLimit {
		return shortened, true
	}
	return cutMarked(string(b), contentLimit), true
}

func shortenStrings(v any) any {
	switch t := v.(type) {
	case string:
		return cutMarked(strings.ToValidUTF8(t, "�"), argumentValueLimit)
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, x := range t {
			out[k] = shortenStrings(x)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, x := range t {
			out[i] = shortenStrings(x)
		}
		return out
	}
	return v
}

func marshalArguments(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

func messageText(attrs map[string]any, text string) {
	cut, truncated := cutText(text)
	attrs[semconv.TermaMessageTextKey] = cut
	attrs[semconv.TermaMessageTruncatedKey] = truncated
}

type tokens struct {
	counts map[string]int64
	status string
}

func readTokens(u *usage) tokens {
	t := tokens{counts: map[string]int64{}, status: semconv.TermaUsageStatusUnavailable}
	if u == nil {
		return t
	}
	invalid := false
	set := func(key string, raws ...json.RawMessage) {
		for _, raw := range raws {
			n, there, ok := count(raw)
			if !there {
				continue
			}
			if !ok {
				invalid = true
				return
			}
			t.counts[key] = n
			return
		}
	}
	set(semconv.GenAIUsageInputTokensKey, u.Input)
	set(semconv.GenAIUsageCacheReadInputTokensKey, u.CacheRead, u.Cached)
	set(semconv.GenAIUsageOutputTokensKey, u.Output)
	set(semconv.GenAIUsageReasoningOutputTokensKey, u.Reasoning)
	switch {
	case invalid:
		t.status, t.counts = semconv.TermaUsageStatusInvalid, nil
	case len(t.counts) == 4:
		t.status = semconv.TermaUsageStatusAvailable
	case len(t.counts) > 0:
		t.status = semconv.TermaUsageStatusPartial
	}
	return t
}

func (t tokens) into(attrs map[string]any) {
	attrs[semconv.TermaUsageStatusKey] = t.status
	for k, v := range t.counts {
		attrs[k] = v
	}
}
