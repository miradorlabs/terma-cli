package antigravity

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
)

const antigravityContentLimit = 16 << 10

const antigravityArgumentValueLimit = 2 << 10

const (
	agyRequestOpen  = "<USER_REQUEST>\n"
	agyRequestClose = "\n</USER_REQUEST>"
	agyMetadataOpen = "<ADDITIONAL_METADATA>"
)

const (
	t3InstructionsOpen  = "<t3_code_instructions>"
	t3InstructionsClose = "</t3_code_instructions>"
	t3RequestOpen       = "<user_request>"
	t3RequestClose      = "</user_request>"
	t3RuntimeOpen       = "<runtime_info>"
	t3RuntimeClose      = "</runtime_info>"
)

func antigravityPrompt(content string) (text string, ok bool) {
	return t3Request(agyRequest(content))
}

func agyRequest(content string) string {
	start := strings.Index(content, agyRequestOpen)
	if start < 0 {
		return content
	}
	body := content[start+len(agyRequestOpen):]
	for end := len(body); end > 0; {
		i := strings.LastIndex(body[:end], agyRequestClose)
		if i < 0 {
			break
		}
		after := strings.TrimLeft(body[i+len(agyRequestClose):], " \t\r\n")
		if after == "" || strings.HasPrefix(after, agyMetadataOpen) {
			return body[:i]
		}
		end = i
	}
	return content
}

func t3Request(text string) (string, bool) {
	s := strings.TrimLeft(strings.TrimPrefix(text, "\uFEFF"), " \t\r\n")
	if !strings.HasPrefix(s, t3InstructionsOpen) {
		return text, true
	}
	i := strings.Index(s, t3InstructionsClose)
	if i < 0 {
		return "", false
	}
	rest := strings.TrimLeft(s[i+len(t3InstructionsClose):], " \t\r\n")
	body, found := strings.CutPrefix(rest, t3RequestOpen)
	if !found {
		return "", false
	}
	for end := len(body); end > 0; {
		k := strings.LastIndex(body[:end], t3RequestClose)
		if k < 0 {
			break
		}
		if t3RequestTail(body[k+len(t3RequestClose):]) {
			req := strings.TrimPrefix(body[:k], "\n")
			return strings.TrimSuffix(req, "\n"), true
		}
		end = k
	}
	return "", false
}

func t3RequestTail(tail string) bool {
	tail = strings.TrimSpace(tail)
	if tail == "" {
		return true
	}
	return strings.HasPrefix(tail, t3RuntimeOpen) && strings.HasSuffix(tail, t3RuntimeClose) &&
		strings.Count(tail, t3RuntimeOpen) == 1 && strings.Count(tail, t3RuntimeClose) == 1
}

func cutText(s string) (string, bool) {
	s = strings.ToValidUTF8(s, "�")
	if len(s) <= antigravityContentLimit {
		return s, false
	}
	return hookrun.TruncateBytes(s, antigravityContentLimit), true
}

func cutResult(s string) string {
	return cutMarked(strings.ToValidUTF8(s, "�"), antigravityContentLimit)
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

func cutArguments(raw json.RawMessage) (any, bool) {
	var args map[string]any
	if len(raw) == 0 || json.Unmarshal(raw, &args) != nil || args == nil {
		return nil, false
	}
	b, err := marshalArguments(args)
	if err != nil {
		return nil, false
	}
	if len(b) <= antigravityContentLimit {
		return args, true
	}
	shortened, _ := shortenStrings(args).(map[string]any)
	if b, err = marshalArguments(shortened); err != nil {
		return nil, false
	}
	if len(b) <= antigravityContentLimit {
		return shortened, true
	}
	return cutMarked(string(b), antigravityContentLimit), true
}

func shortenStrings(v any) any {
	switch t := v.(type) {
	case string:
		return cutMarked(t, antigravityArgumentValueLimit)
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
