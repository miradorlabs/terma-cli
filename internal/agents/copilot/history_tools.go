package copilot

import (
	"bytes"
	"cmp"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/miradorlabs/terma-cli/internal/agents/internal/contexttelemetry"
	"github.com/miradorlabs/terma-cli/internal/semconv"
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
	skillName  string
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
	launch                   *cpTool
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

func (r *cpReplay) latestTool(id string, match func(*cpTool) bool) *cpTool {
	for _, o := range slices.Backward(r.toolOrder) {
		if o.id == id && (match == nil || match(o)) {
			return o
		}
	}
	return nil
}

func spansTurns(set []*cpTool) bool {
	return slices.ContainsFunc(set, func(o *cpTool) bool { return o.inter != set[0].inter })
}

func (r *cpReplay) toolFor(id string, ev cpEnvelope, scope string, in *cpInteraction) *cpTool {
	waiting := func(o *cpTool) bool {
		return !o.started && !o.complete && o.scope == scope && (in == nil || o.inter == in)
	}
	switch ev.Type {
	case "assistant.message", "tool.execution_start":
		if in != nil {
			if t := r.latestTool(id, waiting); t != nil {
				return t
			}
		} else if t := r.untaggedStart(id, scope); t != nil {
			return t
		}
		if in == nil {
			in = r.openInteraction()
		}
	default:
		return r.pendingTool(id, scope, in)
	}
	t := &cpTool{id: id, scope: scope, inter: in, seq: r.seq, start: r.now, end: r.now}
	r.toolOrder = append(r.toolOrder, t)
	return t
}

func (r *cpReplay) untaggedStart(id, scope string) *cpTool {
	var fresh []*cpTool
	for _, o := range r.toolOrder {
		if o.id == id && !o.started && !o.complete && o.scope == scope && r.fresh(o, scope) {
			fresh = append(fresh, o)
		}
	}
	if t := r.latestTool(id, func(o *cpTool) bool { return slices.Contains(fresh, o) && o.inter == r.open }); t != nil {
		return t
	}
	if len(fresh) == 0 || spansTurns(fresh) {
		return nil
	}
	return fresh[len(fresh)-1]
}

func (r *cpReplay) pendingTool(id, scope string, in *cpInteraction) *cpTool {
	var started, unstarted, fresh []*cpTool
	for _, o := range r.toolOrder {
		if o.id != id || o.complete || o.scope != scope || in != nil && o.inter != in {
			continue
		}
		if o.started {
			started = append(started, o)
		} else if unstarted = append(unstarted, o); r.fresh(o, scope) {
			fresh = append(fresh, o)
		}
	}
	switch {
	case in != nil && len(started) > 0:
		return started[0]
	case in != nil && len(unstarted) > 0:
		return unstarted[0]
	case in != nil:
		return nil
	case len(started) > 0:
		if spansTurns(started) || slices.ContainsFunc(fresh, func(o *cpTool) bool { return o.inter != started[0].inter }) {
			return nil
		}
		return started[0]
	case len(unstarted) == 0 || spansTurns(unstarted) || len(fresh) == 0:
		return nil
	}
	return unstarted[0]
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
		if skill, ok := contexttelemetry.ExtractToolSkill(t.name, string(d.Arguments)); ok && t.skillName == "" {
			t.skillName = skill
			r.skillLoads = append(r.skillLoads, cpSkillLoad{
				inter: t.inter, scope: scope, skillName: skill, source: semconv.TermaSkillSourceTool,
				toolCallID: t.id, toolName: t.name, at: r.now,
			})
		}
	case "tool.execution_complete":
		t.complete, t.success, t.end = true, d.Success, r.now
		t.name = cmp.Or(t.name, d.ToolName)
		if t.skillName == "" {
			if skill, ok := contexttelemetry.ExtractToolSkill(t.name, t.args); ok {
				t.skillName = skill
				r.skillLoads = append(r.skillLoads, cpSkillLoad{
					inter: t.inter, scope: scope, skillName: skill, source: semconv.TermaSkillSourceTool,
					toolCallID: t.id, toolName: t.name, at: r.now,
				})
			}
		}
		if d.Result != nil {
			r.bytes.AddToolResult(scope, t.name, int64(len(d.Result.Content)))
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

func (r *cpReplay) subFor(toolCallID string, started bool) (string, *cpSub) {
	key := r.subKey[toolCallID]
	s := r.subs[key]
	launch := r.latestTool(toolCallID, nil)
	if s != nil && (!started || s.launch == launch) {
		return key, s
	}
	if key = toolCallID; r.subs[key] != nil {
		key += "#" + strconv.Itoa(r.seq)
	}
	s = &cpSub{id: key, seq: r.seq, start: r.now, end: r.now, fallback: r.open, launch: launch}
	r.subs[key], r.subKey[toolCallID] = s, key
	return key, s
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
	key, s := r.subFor(d.ToolCallID, ev.Type == "subagent.started")
	if k, ok := r.agentToSub[ev.AgentID]; ok && ev.Type != "subagent.started" && r.subs[k] != nil {
		key, s = k, r.subs[k]
	}
	s.agentName, s.agentType = cmp.Or(d.AgentName, s.agentName), cmp.Or(d.AgentType, s.agentType)
	switch ev.Type {
	case "subagent.started":
		if ev.AgentID != "" {
			r.agentToSub[ev.AgentID] = key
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
		t := r.latestTool(scope, nil)
		if s := r.subs[scope]; s != nil {
			if t = s.launch; t == nil {
				return cmp.Or(s.fallback, r.openInteraction())
			}
		}
		if t == nil {
			break
		}
		if t.scope == "" {
			return cmp.Or(t.inter, r.openInteraction())
		}
		scope = t.scope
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
