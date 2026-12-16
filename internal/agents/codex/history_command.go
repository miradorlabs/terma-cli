package codex

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"

	"github.com/miradorlabs/terma-cli/internal/agents/internal/historyresult"
)

type commandOutput struct {
	token   historyresult.LineToken
	invalid bool
}

func (out *commandOutput) UnmarshalJSON(raw []byte) error {
	if bytes.Equal(raw, []byte("null")) {
		return nil
	}
	if raw[0] != '"' {
		out.invalid = true
		return nil
	}
	out.token = raw
	return nil
}

func (p *codexHistoryParser) rejectSkippedResponse(raw []byte) {
	if p.scanOnly {
		return
	}
	var item struct {
		Type   string `json:"type"`
		CallID string `json:"call_id"`
	}
	if json.Unmarshal(raw, &item) != nil {
		p.rejectObservation(item.CallID)
		return
	}
	switch item.Type {
	case "function_call", "function_call_output", "custom_tool_call", "custom_tool_call_output":
		p.rejectObservation(item.CallID)
	}
}

func (p *codexHistoryParser) rejectObservation(id string) {
	if p.scanOnly {
		return
	}
	p.rejectNested(true)
	if id == "" {
		return
	}
	if call, ok := p.pendingCalls[id]; ok {
		call.withheld = true
		p.pendingCalls[id] = call
		return
	}
	if p.refusedCalls == nil {
		p.refusedCalls = make(map[[32]byte]bool)
	}
	if len(p.refusedCalls) < historyresult.MaxClosed {
		p.refusedCalls[sha256.Sum256([]byte(id))] = true
	}
}

func (p *codexHistoryParser) refusedCall(id string) bool {
	return len(p.refusedCalls) >= historyresult.MaxClosed || p.refusedCalls != nil && p.refusedCalls[sha256.Sum256([]byte(id))]
}

func (c codexPendingCall) matchesCommand() bool {
	switch c.kind() {
	case "exec_command", "shell", "shell_command":
		return !c.custom
	}
	return false
}
