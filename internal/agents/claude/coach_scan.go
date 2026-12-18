package claude

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/coach"
)

const (
	coachScanMax  = 2 << 20
	coachScanJump = 8 << 20
)

type coachLine struct {
	Type    string `json:"type"`
	Message struct {
		Content json.RawMessage `json:"content"`
	} `json:"message"`
}

type coachBlock struct {
	Type      string          `json:"type"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	IsError   bool            `json:"is_error"`
	Content   json.RawMessage `json:"content"`
}

func resultText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &parts) != nil {
		return ""
	}
	var out []string
	for _, p := range parts {
		if p.Type == "text" {
			out = append(out, p.Text)
		}
	}
	return strings.Join(out, "\n")
}

type coachUse struct {
	call   coach.Call
	offset int64
}

var coachEditTools = map[string]bool{"Edit": true, "Write": true, "MultiEdit": true, "NotebookEdit": true}

func scanCoachTranscript(path string, offset int64) (int64, []coach.Call) {
	f, err := os.Open(path)
	if err != nil {
		return offset, nil
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return offset, nil
	}
	size := info.Size()
	if offset > size || offset < 0 {
		offset = 0
	}
	jumped := size-offset > coachScanJump
	if jumped {
		offset = size - coachScanMax
	}
	buf := make([]byte, min(size-offset, coachScanMax))
	n, err := f.ReadAt(buf, offset)
	if err != nil && !errors.Is(err, io.EOF) {
		return offset, nil
	}
	buf = buf[:n]
	start := int64(0)
	if jumped {
		if i := bytes.IndexByte(buf, '\n'); i >= 0 {
			start = int64(i + 1)
		}
	}
	return parseCoachLines(buf, offset, start)
}

func parseCoachLines(buf []byte, base, start int64) (int64, []coach.Call) {
	open := map[string]coachUse{}
	var order []string
	var calls []coach.Call
	pos := start
	resolvedEnd := base + start
	for {
		i := bytes.IndexByte(buf[pos:], '\n')
		if i < 0 {
			break
		}
		line := buf[pos : pos+int64(i)]
		lineAt := base + pos
		pos += int64(i) + 1
		var l coachLine
		if json.Unmarshal(line, &l) != nil || (l.Type != "assistant" && l.Type != "user") {
			continue
		}
		var blocks []coachBlock
		if json.Unmarshal(l.Message.Content, &blocks) != nil {
			continue
		}
		for _, b := range blocks {
			switch b.Type {
			case "tool_use":
				if b.ID != "" && b.Name != "" {
					open[b.ID] = coachUse{call: coachCall(b), offset: lineAt}
					order = append(order, b.ID)
				}
			case "tool_result":
				if u, ok := open[b.ToolUseID]; ok {
					u.call.Failed = b.IsError
					if b.IsError {
						u.call.Error = resultText(b.Content)
					}
					calls = append(calls, u.call)
					delete(open, b.ToolUseID)
					resolvedEnd = base + pos
				}
			}
		}
	}
	next := base + pos
	for _, id := range order {
		if u, ok := open[id]; ok && u.offset >= resolvedEnd && u.offset < next {
			next = u.offset
		}
	}
	return next, calls
}

func coachCall(b coachBlock) coach.Call {
	var in struct {
		Command  string `json:"command"`
		FilePath string `json:"file_path"`
		Path     string `json:"notebook_path"`
	}
	_ = json.Unmarshal(b.Input, &in)
	shape := in.FilePath + in.Path
	if in.Command != "" {
		shape = coach.CommandShape(in.Command)
	}
	return coach.Call{ID: b.ID, Tool: b.Name, Shape: shape, Input: coach.CanonicalInput(b.Input), Edit: coachEditTools[b.Name], Command: in.Command}
}

type coachUsageLine struct {
	Type      string    `json:"type"`
	Timestamp time.Time `json:"timestamp"`
	Message   struct {
		ID    string `json:"id"`
		Usage struct {
			Input         int `json:"input_tokens"`
			Output        int `json:"output_tokens"`
			CacheRead     int `json:"cache_read_input_tokens"`
			CacheCreation int `json:"cache_creation_input_tokens"`
		} `json:"usage"`
	} `json:"message"`
}

func scanCoachUsage(path string, cursor coach.UsageCursor, since time.Time) (coach.UsageCursor, coach.Usage) {
	var u coach.Usage
	f, err := os.Open(path)
	if err != nil {
		return cursor, u
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return cursor, u
	}
	size := info.Size()
	offset := cursor.UsageAt
	if offset > size || offset < 0 {
		cursor = coach.UsageCursor{}
		offset = 0
	}
	if size-offset > coachScanJump {
		offset = size - coachScanMax
	}
	buf := make([]byte, min(size-offset, coachScanMax))
	n, err := f.ReadAt(buf, offset)
	if err != nil && !errors.Is(err, io.EOF) {
		return cursor, u
	}
	buf = buf[:n]
	byID := map[string]coach.Usage{}
	if cursor.UsageLast != "" {
		byID[cursor.UsageLast] = cursor.UsageMax
	}
	pos := 0
	for {
		i := bytes.IndexByte(buf[pos:], '\n')
		if i < 0 {
			break
		}
		line := buf[pos : pos+i]
		pos += i + 1
		if !bytes.Contains(line, []byte(`"usage"`)) {
			continue
		}
		var l coachUsageLine
		if json.Unmarshal(line, &l) != nil || l.Type != "assistant" || l.Message.ID == "" {
			continue
		}
		if !l.Timestamp.IsZero() && l.Timestamp.Before(since) {
			continue
		}
		id, mu := l.Message.ID, l.Message.Usage
		prev, seen := byID[id]
		if !seen {
			u.Calls++
		}
		next := coach.Usage{
			Input: max(prev.Input, mu.Input), Output: max(prev.Output, mu.Output),
			CacheRead: max(prev.CacheRead, mu.CacheRead), CacheCreation: max(prev.CacheCreation, mu.CacheCreation),
		}
		u.Input += next.Input - prev.Input
		u.Output += next.Output - prev.Output
		u.CacheRead += next.CacheRead - prev.CacheRead
		u.CacheCreation += next.CacheCreation - prev.CacheCreation
		byID[id] = next
		cursor.UsageLast, cursor.UsageMax = id, next
	}
	cursor.UsageAt = offset + int64(pos)
	return cursor, u
}
