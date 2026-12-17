package claude

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
)

type claudeToolResult struct {
	scanOnly   bool
	present    bool
	unreadEdit bool
	size       int
	raw        json.RawMessage
}

func (r *claudeToolResult) UnmarshalJSON(b []byte) error {
	r.size, r.raw, r.present = 0, nil, true
	r.unreadEdit = bytes.Equal(b, []byte(`"Error: File has not been read yet. Read it first before writing to it."`))
	if !bytes.Equal(b, []byte("null")) {
		r.size = len(b)
		if !r.scanOnly {
			return r.raw.UnmarshalJSON(b)
		}
	}
	return nil
}

func (r claudeToolResult) outputSpanBytes(name, agentID string, blockSize int) int {
	switch name {
	case "Read", "Bash":
		if agentID != "" && r.size == 0 && (name == "Read" || !r.present) {
			return blockSize
		}
	case "WebSearch":
		return blockSize
	case "Write", "Edit", "WebFetch":
	default:
		if !strings.HasPrefix(name, "mcp__") {
			return 0
		}
	}
	return r.size
}

func (r claudeToolResult) output(name string, block *string) (string, string) {
	if name == "WebSearch" && block != nil {
		return "output", *block
	}
	if name == "Bash" && !r.present && block != nil && *block != "" && len(*block) <= 30_000 &&
		!strings.ContainsAny(*block, "<>\r\n") && !strings.HasPrefix(*block, "Command running in background") {
		return "output", *block
	}
	if name == "Read" && r.size == 0 && block != nil {
		return childRead(*block)
	}
	if strings.HasPrefix(name, "mcp__") {
		return mcpOutput(r.raw)
	}
	var v struct {
		IsImage bool    `json:"isImage"`
		Stdout  *string `json:"stdout"`
		File    struct {
			Content *string `json:"content"`
		} `json:"file"`
		Content *string         `json:"content"`
		Patch   json.RawMessage `json:"structuredPatch"`
		Result  *string         `json:"result"`
	}
	if json.Unmarshal(r.raw, &v) != nil {
		return "", ""
	}
	switch name {
	case "Bash":
		if v.Stdout != nil && !v.IsImage {
			return "output", *v.Stdout
		}
	case "Read":
		if v.File.Content != nil {
			return "content", *v.File.Content
		}
	case "Write":
		if v.Content != nil {
			return "content", *v.Content
		}
	case "Edit":
		if len(v.Patch) > 0 && v.Patch[0] == '[' {
			return "diff", compactRawJSON(v.Patch)
		}
	case "WebFetch":
		if v.Result != nil {
			return "output", *v.Result
		}
	}
	return "", ""
}

func childRead(block string) (string, string) {
	var out strings.Builder
	next := 0
	for line := range strings.SplitSeq(block, "\n") {
		number, text, ok := strings.Cut(line, "\t")
		n, err := strconv.Atoi(number)
		if !ok || err != nil || n < 1 || next != 0 && n != next {
			return "", ""
		}
		if next != 0 {
			out.WriteByte('\n')
		}
		out.WriteString(text)
		next = n + 1
	}
	return "content", out.String()
}

func mcpOutput(raw json.RawMessage) (string, string) {
	if len(raw) > 0 && raw[0] == '"' {
		var text string
		if json.Unmarshal(raw, &text) == nil {
			return "output", text
		}
	}
	var parts []struct {
		Type string  `json:"type"`
		Text *string `json:"text"`
	}
	if json.Unmarshal(raw, &parts) != nil || len(parts) == 0 {
		return "", ""
	}
	var b strings.Builder
	for i, part := range parts {
		if part.Type != "text" || part.Text == nil {
			return "", ""
		}
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(*part.Text)
	}
	return "output", b.String()
}

func claudeOutputAttrs(name, key, text string) []*commonpb.KeyValue {
	const outputLimitUTF16 = 61_440
	const truncationMarker = "\n\n[TRUNCATED - Content exceeds 60KB limit]"
	if name != "Bash" && len(text) > outputLimitUTF16 {
		const prefixUnits = outputLimitUTF16 - len(truncationMarker)
		units, cut := 0, 0
		suffix := truncationMarker
		for i, r := range text {
			units += utf16.RuneLen(r)
			if units > prefixUnits && cut == 0 {
				cut = i
				if units == prefixUnits+1 && r > 0xffff {
					suffix = "\uFFFD" + truncationMarker
				}
			}
			if units > outputLimitUTF16 {
				return []*commonpb.KeyValue{strKV(key, text[:cut]+suffix), boolKV(key+"_truncated", true)}
			}
		}
	}
	return []*commonpb.KeyValue{strKV(key, text)}
}

func (r claudeToolResult) span(lr *logspb.LogRecord, sid, agentID, id string, tool claudePendingTool, block *string) *tracepb.Span {
	hash := sha256.Sum256([]byte(sid + "\x00" + id))
	end := lr.TimeUnixNano
	start := end
	if !tool.At.IsZero() && tool.At.UnixNano() > 0 {
		start = min(end, uint64(tool.At.UnixNano()))
	}
	span := &tracepb.Span{
		Name: "claude_code.tool", Kind: tracepb.Span_SPAN_KIND_INTERNAL,
		TraceId: hash[:16], SpanId: hash[16:24],
		StartTimeUnixNano: start, EndTimeUnixNano: end,
		Attributes: []*commonpb.KeyValue{strKV("session.id", sid), strKV("tool_use_id", id), strKV("tool_name", claudeResultToolName(tool.Name))},
	}
	if agentID != "" {
		span.Attributes = append(span.Attributes, strKV("agent_id", agentID))
	}
	if key, text := r.output(tool.Name, block); key != "" {
		span.Events = []*tracepb.Span_Event{{Name: "tool.output", TimeUnixNano: end, Attributes: claudeOutputAttrs(tool.Name, key, text)}}
		if tool.Name == "Bash" {
			var input struct {
				Command string `json:"command"`
			}
			if json.Unmarshal([]byte(tool.InputJSON), &input) == nil && input.Command != "" {
				span.Attributes = append(span.Attributes, strKV("full_command", input.Command))
			}
		}
	}
	return span
}

type claudeResultBlock struct {
	Content json.RawMessage `json:"content"`
}

func (b claudeResultBlock) decoded(name string) (*string, int) {
	var text string
	var value *string
	switch {
	case len(b.Content) == 0:
		return nil, -1
	case b.Content[0] == '"':
		if json.Unmarshal(b.Content, &text) != nil {
			return nil, -1
		}
		value = &text
		if name == "Bash" && text == "(Bash completed with no output)" {
			return nil, 0
		}
	case b.Content[0] == '[':
		text = compactRawJSON(b.Content)
	default:
		return nil, -1
	}
	size := 0
	for _, r := range text {
		size += utf16.RuneLen(r)
	}
	return value, size
}

func (p *claudeHistoryParser) emitResults(rec *claudeTranscriptLine, sid, agentID string, ts time.Time, blocks []claudeContentBlock) error {
	var contents []claudeResultBlock
	results := 0
	for _, b := range blocks {
		if b.Type == "tool_result" {
			results++
		}
	}
	for i, blk := range blocks {
		if blk.Type != "tool_result" || blk.ToolUseID == "" {
			continue
		}
		tool, seenTool := p.tools[blk.ToolUseID]
		delete(p.tools, blk.ToolUseID)
		if !seenTool || tool.Cwd != rec.Cwd {
			continue
		}
		var content claudeResultBlock
		if !p.scanOnly {
			if contents == nil {
				_ = json.Unmarshal(rec.Message.v.Content, &contents)
			}
			if i < len(contents) {
				content = contents[i]
			}
		}
		if err := p.emitMatchedResult(rec, sid, cmp.Or(agentID, tool.AgentID), ts, tool, blk, content, results == 1); err != nil {
			return err
		}
	}
	return nil
}

func (p *claudeHistoryParser) emitMatchedResult(rec *claudeTranscriptLine, sid, tAgent string, ts time.Time,
	tool claudePendingTool, blk claudeContentBlock, content claudeResultBlock, single bool,
) error {
	if !p.scanOnly {
		p.bytes.AddToolResult(tAgent, tool.Name, int64(blk.Content))
	}
	promptID := cmp.Or(p.promptID, tool.PromptID)
	failed := blk.IsError || rec.PermissionDecision != nil && rec.PermissionDecision.Decision == "deny"
	var skillName string
	if !failed {
		var err error
		skillName, err = p.emitToolSkill(rec.Cwd, rec.GitBranch, sid, tAgent, promptID, blk.ToolUseID, tool, ts)
		if err != nil {
			return err
		}
	}
	if rec.PermissionDecision != nil && rec.PermissionDecision.Decision != "" {
		var decRec *logspb.LogRecord
		if !p.scanOnly {
			decRec = p.makeToolDecisionRecord(sid, tAgent, promptID, blk.ToolUseID, tool.Name, rec.PermissionDecision.Decision, rec.PermissionDecision.Source, ts)
		}
		if err := p.appendToSegment(rec.Cwd, rec.GitBranch, decRec); err != nil {
			return err
		}
	}

	if single && tool.Name == "Edit" && blk.IsError && rec.ToolUseResult.unreadEdit {
		return nil
	}
	size := -1
	var block *string
	var resultBytes int
	if !failed {
		if !p.scanOnly {
			block, size = content.decoded(tool.Name)
		}
		if single {
			resultBytes = rec.ToolUseResult.outputSpanBytes(tool.Name, tAgent, int(blk.Content))
		}
	}
	var trRec *logspb.LogRecord
	var span *tracepb.Span
	if !p.scanOnly {
		trRec = p.makeToolResultRecord(sid, tAgent, promptID, blk.ToolUseID, tool, failed, size, skillName, ts)
		if resultBytes > 0 {
			span = rec.ToolUseResult.span(trRec, sid, tAgent, blk.ToolUseID, tool, block)
		}
	}
	return p.appendRecord(rec.Cwd, rec.GitBranch, trRec, span, resultBytes)
}
