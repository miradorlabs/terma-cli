package claude

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/coach"
)

const (
	coachScanMax  = 2 << 20
	coachScanJump = 8 << 20
	coachScanHold = 16
	coachTailMax  = 512 << 10
)

type coachLine struct {
	Type    string `json:"type"`
	Message struct {
		Content json.RawMessage `json:"content"`
	} `json:"message"`
	DenialKind         string `json:"toolDenialKind"`
	PermissionDecision struct {
		Decision string `json:"decision"`
	} `json:"permissionDecision"`
}

func (l coachLine) notRun() bool {
	return l.DenialKind != "" || l.PermissionDecision.Decision == "deny" || l.PermissionDecision.Decision == "reject"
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
	call     coach.Call
	offset   int64
	resolved int
}

var coachEditTools = map[string]bool{"Edit": true, "Write": true, "MultiEdit": true, "NotebookEdit": true}

func readCoachWindow(path string, offset int64) ([]byte, int64) {
	f, err := os.Open(path)
	if err != nil {
		return nil, offset
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil, offset
	}
	size := info.Size()
	if offset > size {
		offset = size
	}
	if size-offset > coachScanJump {
		offset = size - coachScanMax
	}
	from := max(0, offset-1)
	end := min(size, offset+coachScanMax)
	buf := make([]byte, end-from)
	n, err := f.ReadAt(buf, from)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, offset
	}
	buf = buf[:n]
	if from < offset {
		i := bytes.IndexByte(buf, '\n')
		if i < 0 {
			return nil, max(offset, from+int64(n))
		}
		buf, offset = buf[i+1:], from+int64(i+1)
	}
	return buf, offset
}

func coachScanEnd(buf []byte, base, consumed int64) int64 {
	if consumed == 0 && len(buf) == coachScanMax {
		return base + coachScanMax
	}
	return base + consumed
}

func scanCoachTranscript(path string, offset int64) (int64, []coach.Call) {
	if offset == coach.TranscriptEnd {
		return scanCoachTail(path)
	}
	buf, base := readCoachWindow(path, offset)
	return parseCoachLines(buf, base, 0)
}

func scanCoachTail(path string) (int64, []coach.Call) {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return coach.TranscriptEnd, nil
	}
	size := info.Size()
	buf, base := readCoachWindow(path, max(0, size-coachTailMax))
	_, calls := parseCoachLines(buf, base, 0)
	return size, calls
}

func parseCoachLines(buf []byte, base, start int64) (int64, []coach.Call) {
	open := map[string]coachUse{}
	var order []string
	var calls []coach.Call
	pos := start
	resolved := 0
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
					open[b.ID] = coachUse{call: coachCall(b), offset: lineAt, resolved: resolved}
					order = append(order, b.ID)
				}
			case "tool_result":
				if u, ok := open[b.ToolUseID]; ok {
					u.call.Failed, u.call.NotRun = b.IsError, l.notRun()
					if b.IsError {
						u.call.Error = resultText(b.Content)
					}
					calls = append(calls, u.call)
					delete(open, b.ToolUseID)
					resolved++
				}
			}
		}
	}
	next := coachScanEnd(buf, base, pos)
	for _, id := range order {
		u, ok := open[id]
		if !ok || (u.offset == base && len(buf) == coachScanMax) || resolved-u.resolved > coachScanHold {
			continue
		}
		if u.offset < next {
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
