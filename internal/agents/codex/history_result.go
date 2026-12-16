package codex

import (
	"bytes"
	"encoding/json"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/internal/contexttelemetry"
	"github.com/miradorlabs/terma-cli/internal/agents/internal/historyresult"
)

type continuationState uint8

const (
	_ continuationState = iota
	continuationAllowed
	continuationBlocked
)

var codexResult = agents.HistoryResult{
	Scope: codexOTLPScope, CallIDKey: "call_id", Event: "codex.tool_result", InternalKey: "output", WireKey: "output",
	RequiresPrompts: func(name string) bool {
		switch strings.ToLower(name) {
		case "request_user_input", "wait_agent", "wait_agents":
			return true
		}
		return false
	},
}

type resultOrigin struct {
	Thread  historyresult.LineToken `json:"thread_id"`
	Session historyresult.LineToken `json:"session_id"`
	Status  historyresult.LineToken `json:"status"`
}

func (p *codexHistoryParser) trustedContext(raw []byte) bool {
	var origin resultOrigin
	return !p.unsafeLine && json.Unmarshal(raw, &origin) == nil && origin.matches(p.sessionID)
}

func refused(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "deny", "reject", "decline", "declined", "denied", "rejected", "refused", "permission_denied":
		return true
	}
	return false
}

func (o resultOrigin) matches(session string) bool {
	if session == "" {
		return false
	}
	for _, raw := range []historyresult.LineToken{o.Thread, o.Session} {
		var id string
		if raw != nil && (json.Unmarshal(raw, &id) != nil || id != session) {
			return false
		}
	}
	var status string
	return o.Status == nil || json.Unmarshal(o.Status, &status) == nil && !refused(status)
}

func selectedOutput(first, second historyresult.LineToken) historyresult.LineToken {
	for _, raw := range []historyresult.LineToken{first, second} {
		if len(raw) > 0 && !bytes.Equal(raw, []byte("null")) && !bytes.Equal(raw, []byte(`""`)) {
			return raw
		}
	}
	return nil
}

func supportedOutput(raw []byte) bool {
	if len(raw) == 0 || raw[0] == '"' || bytes.Equal(raw, []byte("null")) {
		return true
	}
	if raw[0] != '[' {
		return false
	}
	var parts []map[string]historyresult.LineToken
	if json.Unmarshal(raw, &parts) != nil {
		return false
	}
	for _, part := range parts {
		var kind, text historyresult.LineToken
		for k, v := range part {
			switch strings.ToLower(k) {
			case "type":
				kind = v
			case "text":
				text = v
			}
		}
		if text == nil {
			continue
		}
		if text[0] != '"' {
			return false
		}
		if kind == nil {
			if len(part) != 1 {
				return false
			}
			continue
		}
		var typ string
		if json.Unmarshal(kind, &typ) != nil {
			return false
		}
		switch typ {
		case "text", "input_text", "output_text":
		default:
			return false
		}
	}
	return true
}

func (p *codexHistoryParser) openTool(id, name, args string, custom bool, origin resultOrigin, ts time.Time) {
	p.awaitingContext = false
	if !p.scanOnly {
		p.bytes.AddTools("", int64(len(args)))
	} else if !contexttelemetry.MayCarryToolSkill(name) {
		args = ""
	}
	call := codexPendingCall{Name: name, Arguments: args, Cwd: p.cwd, At: ts, TraceID: p.traceBytes, custom: custom}
	if !p.scanOnly {
		_, collision := p.pendingCalls[id]
		call.withheld = id == "" || collision || p.refusedCall(id) || p.unsafeLine || p.untrusted || !origin.matches(p.sessionID)
		if call.wrapper() && len(p.pendingCalls) > 0 {
			call.withheld = true
		}
		if call.kind() == "write_stdin" && p.continuation != continuationAllowed {
			call.withheld = true
		}
		if !call.withheld && (call.command() || p.wrapperID != "") && !call.wrapper() {
			call.withheld = !p.admitResult(call, origin, "")
		}
		if call.withheld {
			p.rejectNested(true)
		} else if call.wrapper() {
			p.wrapperID = id
		}
	}
	if id != "" {
		p.pendingCalls[id] = call
	}
}

func (c codexPendingCall) kind() string  { return strings.ToLower(strings.TrimSpace(c.Name)) }
func (c codexPendingCall) wrapper() bool { return c.kind() == "exec" }

func (c codexPendingCall) command() bool {
	switch c.kind() {
	case "exec_command", "shell", "shell_command", "exec", "write_stdin":
		return true
	}
	return false
}

func (p *codexHistoryParser) rejectNested(disable bool) {
	if id := p.wrapperID; id != "" {
		call := p.pendingCalls[id]
		call.withheld = true
		p.pendingCalls[id] = call
		p.wrapperID = ""
	}
	if disable {
		p.continuation = continuationBlocked
	}
}

func (p *codexHistoryParser) admitResult(call codexPendingCall, origin resultOrigin, commandDir string) bool {
	if p.unsafeLine || p.untrusted || !origin.matches(p.sessionID) || call.withheld || len(p.closedCalls) >= historyresult.MaxClosed {
		return false
	}
	if call.kind() == "write_stdin" && p.continuation != continuationAllowed {
		return false
	}
	if call.wrapper() && (!call.nested || len(p.pendingCalls) != 1) {
		return false
	}
	args := call.Arguments
	if call.custom && !strings.HasPrefix(strings.TrimSpace(args), "{") {
		args = ""
	}
	return p.admitPath.Allows(p.cwd, call.Name, args, commandDir)
}

func (p *codexHistoryParser) authorizedText(call codexPendingCall, ok, success bool, text string) string {
	if !ok {
		p.rejectNested(call.command())
		return ""
	}
	if call.kind() == "exec_command" && p.continuation != continuationBlocked {
		p.continuation = continuationAllowed
	}
	if id := p.wrapperID; id != "" {
		outer := p.pendingCalls[id]
		outer.nested = true
		outer.promptOnly = outer.promptOnly || !success || codexResult.RequiresPrompts(strings.TrimSpace(call.Name))
		p.pendingCalls[id] = outer
	}
	return text
}

func (p *codexHistoryParser) pairedOutput(id string, custom bool, raw historyresult.LineToken, origin resultOrigin, ts time.Time) error {
	call, had := p.pendingCalls[id]
	allowed := !p.scanOnly && had && call.custom == custom && p.admitResult(call, origin, "")
	if !p.closeCall(id) || !had || call.Cwd != p.cwd {
		if !p.scanOnly {
			p.rejectNested(true)
		}
		return nil
	}
	p.resultBytes += len(raw)
	output := json.RawMessage(raw)
	if p.scanOnly {
		p.ensureSegment(ts)
		if contexttelemetry.MayCarryToolSkill(call.Name) {
			if _, ok := contexttelemetry.ExtractToolSkill(call.Name, call.Arguments); ok && codexOutputSuccess(output, decodeCodexOutput(output)) {
				p.segCount++
			}
		}
		p.segCount++
		return p.maybeFlushSegmentChunk()
	}
	out := decodeCodexOutput(output)
	p.bytes.AddToolResult("", call.Name, int64(len(out)))
	success := codexOutputSuccess(output, out)
	out = p.authorizedText(call, allowed && supportedOutput(raw), success, out)
	if out != "" && call.promptOnly {
		if p.promptOnlyCalls == nil {
			p.promptOnlyCalls = map[string]bool{}
		}
		p.promptOnlyCalls[id] = true
	}
	durMs := int64(-1)
	if !call.At.IsZero() && !ts.IsZero() && !ts.Before(call.At) {
		durMs = ts.Sub(call.At).Milliseconds()
	}
	trace := call.TraceID
	if len(trace) == 0 {
		trace = p.traceBytes
	}
	return p.emitToolResult(id, call.Name, call.Arguments, out, success, durMs, trace, ts)
}
