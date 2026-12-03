package relay

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
)

const roleTool = "tool"

var (
	saidRoles   = []string{"user", "assistant", "system"}
	saidParts   = []string{"text", "reasoning"}
	messageKeys = []string{"role", "name", "finish_reason", "parts"}
)

type message struct {
	Role         string            `json:"role"`
	Name         string            `json:"name,omitempty"`
	FinishReason string            `json:"finish_reason,omitempty"`
	Parts        []json.RawMessage `json:"parts"`
}

type saidPart struct {
	Type    string `json:"type"`
	Content string `json:"content"`
}

func withoutToolParts(v *commonpb.AnyValue) (said string, did, ok bool) {
	raw, isString := v.GetValue().(*commonpb.AnyValue_StringValue)
	if !isString {
		return "", false, false
	}
	var keys []map[string]json.RawMessage
	var msgs []message
	if json.Unmarshal([]byte(raw.StringValue), &keys) != nil || json.Unmarshal([]byte(raw.StringValue), &msgs) != nil {
		return "", false, false
	}
	for i := range msgs {
		if _, has := keys[i]["parts"]; !has || msgs[i].Role == "" {
			return "", false, false
		}
		for key := range keys[i] {
			did = did || !slices.Contains(messageKeys, key)
		}
		said := slices.ContainsFunc(saidRoles, func(r string) bool { return strings.EqualFold(msgs[i].Role, r) })
		if !strings.EqualFold(msgs[i].Role, roleTool) && msgs[i].Name != "" {
			msgs[i].Name, did = "", true
		}
		kept := make([]json.RawMessage, 0, len(msgs[i].Parts))
		for _, p := range msgs[i].Parts {
			part, ok := textPart(p)
			if !ok || !said {
				did = true
				continue
			}
			b, err := compactJSON(part)
			if err != nil {
				return "", false, false
			}
			kept = append(kept, b)
		}
		msgs[i].Parts = kept
	}
	b, err := compactJSON(msgs)
	if err != nil {
		return "", false, false
	}
	return string(b), did, true
}

func textPart(p json.RawMessage) (saidPart, bool) {
	var keys map[string]json.RawMessage
	var part saidPart
	if json.Unmarshal(p, &keys) != nil || len(keys) != 2 || keys["type"] == nil || keys["content"] == nil ||
		json.Unmarshal(p, &part) != nil {
		return saidPart{}, false
	}
	return part, slices.Contains(saidParts, part.Type)
}

func compactJSON(v any) (json.RawMessage, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(b.Bytes(), []byte("\n")), nil
}
