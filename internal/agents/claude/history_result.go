package claude

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"encoding/json/jsontext"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/internal/historyresult"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

type claudePendingTool struct {
	withheld  bool
	Name      string
	InputJSON string
	Cwd       string
	At        time.Time
	PromptID  string
	AgentID   string
}

var claudeResult = agents.HistoryResult{
	Scope: claudeOTLPScope, Event: "tool_result", InternalKey: semconv.GenAIToolCallResultKey, WireKey: "response",
	RequiresPrompts: func(name string) bool {
		switch strings.ToLower(name) {
		case "askuserquestion", "exitplanmode", "agent", "task", "taskoutput", "agentoutput":
			return true
		}
		return false
	},
}

func deniedResult(rec *claudeTranscriptLine) bool {
	if rec.PermissionDecision == nil {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(rec.PermissionDecision.Decision)) {
	case "deny", "denied", "reject", "rejected", "decline", "declined":
		return true
	}
	return false
}

func (p *claudeHistoryParser) rememberDenial(line []byte, role string) {
	var row struct {
		Message struct {
			Content historyresult.LineToken `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(line, &row) != nil {
		return
	}
	d := jsontext.NewDecoder(bytes.NewBuffer(row.Message.Content), jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))
	if start, err := d.ReadToken(); err != nil || start.Kind() != '[' {
		return
	}
	for d.PeekKind() != ']' && len(p.closed) < historyresult.MaxClosed {
		raw, err := d.ReadValue()
		if err != nil {
			return
		}
		var block struct {
			Type      string `json:"type"`
			ID        string `json:"id"`
			ToolUseID string `json:"tool_use_id"`
		}
		_ = json.Unmarshal(raw, &block)
		switch {
		case role == "user" && block.Type == "tool_result" && block.ToolUseID != "":
			p.closeResult(block.ToolUseID)
		case role == "assistant" && block.Type == "tool_use" && block.ID != "":
			p.closeResult(block.ID)
		}
	}
}

func (p *claudeHistoryParser) closeResult(id string) bool {
	if p.scanOnly || len(p.closed) >= historyresult.MaxClosed {
		return false
	}
	key := sha256.Sum256([]byte(id))
	if p.closed[key] {
		return false
	}
	if p.closed == nil {
		p.closed = map[[32]byte]bool{}
	}
	p.closed[key] = true
	return true
}

func (p *claudeHistoryParser) rememberTool(id string, tool claudePendingTool) {
	if _, exists := p.tools[id]; exists {
		tool.withheld = true
	}
	if len(p.tools) >= 1024 {
		for old := range p.tools {
			p.closeResult(old)
		}
		clear(p.tools)
	}
	p.tools[id] = tool
}

type claudeResultBlock struct {
	Content historyresult.LineToken `json:"content"`
}

func (p *claudeHistoryParser) resultText(rec *claudeTranscriptLine, agent string, tool claudePendingTool, blocks *[]claudeResultBlock, index int) string {
	if tool.withheld || tool.AgentID != agent || rec.unsafeResult || p.sessionID == "" {
		return ""
	}
	if deniedResult(rec) {
		return ""
	}
	if !p.admitPath.Allows(rec.Cwd, tool.Name, tool.InputJSON, "") {
		return ""
	}
	if *blocks == nil && json.Unmarshal(rec.Message.v.Content, blocks) != nil {
		return ""
	}
	if index >= len(*blocks) {
		return ""
	}
	return claudeResultText((*blocks)[index].Content)
}

func claudeResultText(raw []byte) string {
	if len(raw) == 0 {
		return ""
	}
	if raw[0] == '"' {
		var value string
		if json.Unmarshal(raw, &value) == nil {
			return value
		}
		return ""
	}
	if raw[0] != '[' {
		return ""
	}
	var texts historyresult.TextJoiner
	historyresult.VisitParts(raw, func(part historyresult.TextPart) {
		if part.Type == "text" && part.TextKind == '"' {
			texts.Add(part.Text, "\n")
		}
	})
	return texts.String()
}
