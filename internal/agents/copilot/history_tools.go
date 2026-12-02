package copilot

import (
	"bytes"
	"cmp"
	"encoding/json"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	maxMessageBytes   = 60 << 10
	maxPatchArgsBytes = 64 << 10
	maxToolBytes      = 16 << 10
	maxScopeDepth     = 64
)

var historyEditTools = map[string]bool{
	"Edit": true, "Write": true, "MultiEdit": true, "NotebookEdit": true,
	"apply_patch": true, "create_file": true, "replace_string_in_file": true, "multi_replace_string_in_file": true,
	"insert_edit_into_file": true, "edit_notebook_file": true, "edit": true, "create": true,
	"edit_file": true, "write_file": true, "multi_edit": true,
	"str_replace": true, "str_replace_editor": true, "str_replace_based_edit_tool": true,
}

var shellTools = map[string]bool{"bash": true, "powershell": true, "local_shell": true}

type cpTool struct {
	id, name   string
	args       string
	command    string
	editPaths  []string
	mcpServer  string
	mcpTool    string
	scope      string
	inter      *cpInteraction
	seq        int
	start, end time.Time
	started    bool
	complete   bool
	success    bool
	result     string
	errCode    string
	denied     bool
	exit       *int64
	fileEdits  []string
}

type cpSub struct {
	id, agentName, agentType string
	start, end               time.Time
	failed                   bool
	seq                      int
	fallback                 *cpInteraction
}

func capUTF8(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return strings.Clone(s[:cut])
}

func (t *cpTool) setArgs(toolName string, raw json.RawMessage) {
	t.name = cmp.Or(toolName, t.name)
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || string(raw) == "null" {
		return
	}
	var obj struct {
		Command json.RawMessage `json:"command"`
	}
	_ = json.Unmarshal(raw, &obj)
	var command string
	_ = json.Unmarshal(obj.Command, &command)
	view := (t.name == "str_replace_editor" || t.name == "str_replace_based_edit_tool") && command == "view"
	if historyEditTools[t.name] && !view {
		t.editPaths = editedPaths(raw)
	}
	if shellTools[t.name] {
		t.command = capUTF8(command, maxToolBytes)
	}
	limit := maxToolBytes
	if t.name == "apply_patch" {
		limit = maxPatchArgsBytes
	}
	var str string
	if json.Unmarshal(raw, &str) == nil {
		t.args = capUTF8(str, limit)
		return
	}
	var buf bytes.Buffer
	if json.Compact(&buf, raw) == nil {
		t.args = capUTF8(buf.String(), limit)
	}
}

func (r *cpReplay) fresh(t *cpTool, scope string) bool {
	return scope != "" || r.open == nil || t.inter == r.open || t.seq > r.openSeq
}

func (r *cpReplay) toolFor(id string, ev cpEnvelope, scope string, in *cpInteraction) *cpTool {
	t := r.tools[id]
	usable := t != nil && !t.complete && t.scope == scope
	switch ev.Type {
	case "assistant.message":
		if usable && !t.started && t.inter == in {
			return t
		}
	case "tool.execution_start":
		if usable && !t.started && (in != nil && t.inter == in || in == nil && r.fresh(t, scope)) {
			return t
		}
		if in == nil {
			in = r.openInteraction()
		}
	case "tool.execution_complete":
		return r.pendingTool(id, scope, in)
	default:
		if usable && (in != nil && t.inter == in || in == nil && r.fresh(t, scope)) {
			return t
		}
		return nil
	}
	t = &cpTool{id: id, scope: scope, inter: in, seq: r.seq, start: r.now, end: r.now}
	r.tools[id] = t
	r.toolOrder = append(r.toolOrder, t)
	return t
}

func (r *cpReplay) pendingTool(id, scope string, in *cpInteraction) *cpTool {
	var started, unstarted []*cpTool
	for _, o := range r.toolOrder {
		if o.id != id || o.complete || o.scope != scope || in != nil && o.inter != in {
			continue
		}
		if o.started {
			started = append(started, o)
		} else {
			unstarted = append(unstarted, o)
		}
	}
	for _, set := range [][]*cpTool{started, unstarted} {
		if len(set) == 0 {
			continue
		}
		if slices.ContainsFunc(set, func(o *cpTool) bool { return o.inter != set[0].inter }) || in == nil && !set[0].started && !r.fresh(set[0], scope) {
			return nil
		}
		return set[0]
	}
	return nil
}

func (r *cpReplay) tool(ev cpEnvelope) {
	var d struct {
		ToolCallID       string          `json:"toolCallId"`
		ToolName         string          `json:"toolName"`
		Arguments        json.RawMessage `json:"arguments"`
		MCPServerName    string          `json:"mcpServerName"`
		MCPToolName      string          `json:"mcpToolName"`
		InteractionID    string          `json:"interactionId"`
		AgentID          string          `json:"agentId"`
		ParentToolCallID string          `json:"parentToolCallId"`
		Success          bool            `json:"success"`
		Result           *struct {
			Content  string `json:"content"`
			Contents []struct {
				Type     string `json:"type"`
				ExitCode *int64 `json:"exitCode"`
			} `json:"contents"`
		} `json:"result"`
		Error *struct {
			Code string `json:"code"`
		} `json:"error"`
		ShellExecution *struct {
			ExitCode *int64 `json:"exitCode"`
		} `json:"shellExecution"`
		FileEdits []struct {
			Path string `json:"path"`
		} `json:"fileEdits"`
	}
	if !decodeCp(ev.Data, &d) || d.ToolCallID == "" {
		return
	}
	var perm struct {
		Result struct {
			Kind string `json:"kind"`
		} `json:"result"`
	}
	scope := r.scopeOf(ev, d.AgentID, d.ParentToolCallID)
	var in *cpInteraction
	switch {
	case scope != "":
		in = r.rootOfScope(scope)
	case d.InteractionID != "":
		if in = r.byInter[d.InteractionID]; in == nil {
			return
		}
	}
	t := r.toolFor(d.ToolCallID, ev, scope, in)
	if t == nil {
		return
	}
	switch ev.Type {
	case "tool.execution_start":
		t.started, t.start, t.end, t.seq = true, r.now, r.now, r.seq
		t.setArgs(d.ToolName, d.Arguments)
		t.mcpServer, t.mcpTool = d.MCPServerName, d.MCPToolName
	case "tool.execution_complete":
		t.complete, t.success, t.end = true, d.Success, r.now
		t.name = cmp.Or(t.name, d.ToolName)
		if d.Result != nil {
			t.result = capUTF8(d.Result.Content, maxToolBytes)
			for _, c := range d.Result.Contents {
				if t.exit == nil && c.ExitCode != nil && (c.Type == "" || c.Type == "shell_exit") {
					t.exit = c.ExitCode
				}
			}
		}
		if d.ShellExecution != nil && d.ShellExecution.ExitCode != nil {
			t.exit = d.ShellExecution.ExitCode
		}
		if d.Error != nil {
			t.errCode = d.Error.Code
			t.denied = t.denied || d.Error.Code == "denied"
		}
		t.fileEdits = t.fileEdits[:0]
		for _, fe := range d.FileEdits {
			if fe.Path != "" {
				t.fileEdits = append(t.fileEdits, fe.Path)
			}
		}
	case "permission.completed":
		if decodeCp(ev.Data, &perm) && strings.HasPrefix(perm.Result.Kind, "denied-") {
			t.denied = true
			t.end = later(t.end, r.now)
		}
	}
	if t.inter != nil {
		t.inter.end = later(t.inter.end, r.now)
	}
}

func (r *cpReplay) subFor(id string) *cpSub {
	if s := r.subs[id]; s != nil {
		return s
	}
	s := &cpSub{id: id, seq: r.seq, start: r.now, end: r.now, fallback: r.open}
	r.subs[id] = s
	return s
}

func (r *cpReplay) subagent(ev cpEnvelope) {
	var d struct {
		ToolCallID string  `json:"toolCallId"`
		AgentName  string  `json:"agentName"`
		AgentType  string  `json:"agentType"`
		DurationMs float64 `json:"durationMs"`
	}
	if !decodeCp(ev.Data, &d) || d.ToolCallID == "" {
		return
	}
	s := r.subFor(d.ToolCallID)
	s.agentName, s.agentType = cmp.Or(d.AgentName, s.agentName), cmp.Or(d.AgentType, s.agentType)
	switch ev.Type {
	case "subagent.started":
		if ev.AgentID != "" {
			r.agentToSub[ev.AgentID] = d.ToolCallID
		}
		s.start, s.end = r.now, r.now
	default:
		s.end = r.now
		if d.DurationMs > 0 && d.DurationMs < 1e10 && !s.end.IsZero() {
			s.start = s.end.Add(-time.Duration(d.DurationMs * float64(time.Millisecond)))
		}
		s.failed = ev.Type == "subagent.failed"
	}
}

func (r *cpReplay) rootOfScope(scope string) *cpInteraction {
	for range maxScopeDepth {
		if scope == "" {
			break
		}
		if t := r.tools[scope]; t != nil {
			if t.scope == "" {
				return cmp.Or(t.inter, r.openInteraction())
			}
			scope = t.scope
			continue
		}
		if s := r.subs[scope]; s != nil && s.fallback != nil {
			return s.fallback
		}
		break
	}
	return r.openInteraction()
}

func (t *cpTool) touched() []string {
	if len(t.fileEdits) > 0 {
		return t.fileEdits
	}
	if t.complete && t.success && !t.denied {
		return t.editPaths
	}
	return nil
}
