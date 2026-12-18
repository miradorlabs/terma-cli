package claude

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"

	"github.com/miradorlabs/terma-cli/internal/agents"
)

var claudeSubagentCommit = regexp.MustCompile(`"command":"(?:[^"\\]|\\.)*?\bgit\b(?:[^"\\]|\\.)*?\bcommit\b`)

func (p *claudeHistoryParser) subagentCommitted(raw json.RawMessage) bool {
	var res claudeAgentResult
	if json.Unmarshal(raw, &res) != nil || p.subagentFiles[res.AgentID] == "" {
		return false
	}
	data, err := os.ReadFile(p.subagentFiles[res.AgentID])
	return err != nil || claudeSubagentCommit.Match(data)
}

const emptyBashResult = "(Bash completed with no output)"

type claudeToolResult struct {
	scanOnly  bool
	present   bool
	emptySpan bool
	size      int
	raw       json.RawMessage
}

func (r *claudeToolResult) UnmarshalJSON(b []byte) error {
	*r = claudeToolResult{scanOnly: r.scanOnly, present: true}
	if !bytes.Equal(b, []byte("null")) {
		r.size = len(b)
		r.emptySpan = unsupportedResult(b)
		if !r.scanOnly && !r.emptySpan {
			return r.raw.UnmarshalJSON(b)
		}
	}
	return nil
}

func unsupportedResult(b []byte) bool {
	switch b[0] {
	case '{':
		var kind struct {
			Type    string `json:"type"`
			IsImage bool   `json:"isImage"`
		}
		return json.Unmarshal(b, &kind) == nil && (kind.IsImage || kind.Type == "image")
	case '[':
		var parts []struct {
			Type string             `json:"type"`
			Text *claudeContentSize `json:"text"`
		}
		if json.Unmarshal(b, &parts) != nil || len(parts) == 0 {
			return true
		}
		for _, part := range parts {
			if part.Type != "text" || part.Text == nil {
				return true
			}
		}
	}
	return false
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
		if *block == emptyBashResult {
			return "output", ""
		}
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

func (r claudeToolResult) span(lr *logspb.LogRecord, sid, agentID, id string, tool claudePendingTool, block *string) (*tracepb.Span, *agents.HistoryGit) {
	var commit *agents.HistoryGit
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
	key, text := r.output(tool.Name, block)
	if key != "" {
		span.Events = []*tracepb.Span_Event{{Name: "tool.output", TimeUnixNano: end, Attributes: claudeOutputAttrs(tool.Name, key, text)}}
	}
	if tool.Name == "Bash" {
		var input struct {
			Command    string `json:"command"`
			Background bool   `json:"run_in_background"`
		}
		if json.Unmarshal([]byte(tool.InputJSON), &input) == nil && input.Command != "" {
			if key != "" {
				span.Attributes = append(span.Attributes, strKV("full_command", input.Command))
			}
			if strings.Contains(input.Command, "commit") {
				commit = &agents.HistoryGit{Tool: claudeTool, Command: input.Command, Output: text, SetID: func(sha string) {
					lr.Attributes = append(lr.Attributes, strKV("tool_parameters", `{"git_commit_id":"`+sha+`"}`))
				}}
				if input.Background {
					commit.Output = ""
				}
			}
		}
	}
	return span, commit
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
		if name == "Bash" && text == emptyBashResult {
			return value, 0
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
			if seenTool && !p.scanOnly && tool.Name == "Bash" && strings.Contains(tool.InputJSON, "commit") {
				p.segGit = append(p.segGit, agents.HistoryGit{Tool: claudeTool, Command: "git commit", At: ts})
			}
			continue
		}
		var content claudeResultBlock
		tAgent := cmp.Or(agentID, tool.AgentID)
		if !p.scanOnly || rec.ToolUseResult.size == 0 && rec.ToolUseResult.outputSpanBytes(tool.Name, tAgent, int(blk.Content)) > 0 {
			if contents == nil {
				_ = json.Unmarshal(rec.Message.v.Content, &contents)
			}
			if i < len(contents) {
				content = contents[i]
			}
		}
		if err := p.emitMatchedResult(rec, sid, tAgent, ts, tool, blk, content, results == 1); err != nil {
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
	failed := blk.IsError || rec.PermissionDecision != nil && (rec.PermissionDecision.Decision == "deny" || rec.PermissionDecision.Decision == "reject")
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
	} else if single && tool.Name == "Edit" && blk.IsError &&
		(bytes.Contains(rec.Message.v.Content, []byte(`"<tool_use_error>`)) || bytes.Contains(rec.Message.v.Content, []byte(`"\u003ctool_use_error\u003e`))) {
		return nil
	}
	size := -1
	var block *string
	var resultBytes int
	if !failed {
		if len(content.Content) > 0 {
			block, size = content.decoded(tool.Name)
		}
		if single {
			resultBytes = rec.ToolUseResult.outputSpanBytes(tool.Name, tAgent, int(blk.Content))
		}
	}
	var trRec *logspb.LogRecord
	var span *tracepb.Span
	var commit *agents.HistoryGit
	if !p.scanOnly {
		trRec = p.makeToolResultRecord(sid, tAgent, promptID, blk.ToolUseID, tool, failed, size, skillName, ts)
		if resultBytes > 0 || !failed && tool.Name == "Bash" && strings.Contains(tool.InputJSON, "commit") {
			span, commit = rec.ToolUseResult.span(trRec, sid, tAgent, blk.ToolUseID, tool, block)
		}
		if !failed && (tool.Name == "Edit" || tool.Name == "Write" || tool.Name == "MultiEdit" || tool.Name == "NotebookEdit") {
			var in claudeHookInput
			if json.Unmarshal([]byte(tool.InputJSON), &in.ToolInput) == nil {
				if edits := slices.DeleteFunc(editedPaths(&in), func(s string) bool { return s == "" }); len(edits) > 0 {
					commit = &agents.HistoryGit{Edits: edits, Tool: claudeTool, CallID: blk.ToolUseID, Name: tool.Name}
				}
			}
		}
		if isClaudeAgentTool(tool.Name) && p.subagentCommitted(rec.ToolUseResult.raw) {
			commit = &agents.HistoryGit{Tool: claudeTool, Command: "git commit"}
		}
		if commit != nil {
			commit.At = ts
		}
	}
	hasSpan := resultBytes > 0
	if rec.ToolUseResult.emptySpan {
		resultBytes = 0
	} else if hasSpan && rec.ToolUseResult.size == 0 {
		if _, text := rec.ToolUseResult.output(tool.Name, block); text == "" {
			resultBytes = 0
		}
	}
	return p.appendRecord(rec.Cwd, rec.GitBranch, trRec, span, resultBytes, hasSpan, commit)
}
