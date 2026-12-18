package codex

import (
	"crypto/sha256"
	"errors"
	"time"
)

var errUnplaced = errors.New("unplaced Codex rollout line")

var codexItemKinds = map[string]bool{
	"UserMessage": true, "FunctionCallOutput": true, "HookPrompt": true, "AgentMessage": true, "Plan": true,
	"Reasoning": true, "CommandExecution": true, "DynamicToolCall": true, "CollabAgentToolCall": true,
	"SubAgentActivity": true, "WebSearch": true, "ImageView": true, "Extension": true, "ImageGeneration": true,
	"EnteredReviewMode": true, "ExitedReviewMode": true, "FileChange": true, "McpToolCall": true, "ContextCompaction": true,
}

func (p *codexHistoryParser) bindUnplaced() {
	p.bindWrapperCwd("", false)
	p.itemSeq++
	p.itemCwd, p.singleLocationSince = "", p.itemSeq
}

func (p *codexHistoryParser) acceptCommand(id, turn string) bool {
	if turn != "" && turn != p.turnID {
		return false
	}
	if !p.multiCwd {
		return true
	}
	_, pending := p.pendingCalls[id]
	return pending || turn != "" && !p.turnMoved
}

func (p *codexHistoryParser) retireCalls() {
	p.command = nil
	for id := range p.pendingCalls {
		p.closeCall(id)
	}
}

func (p *codexHistoryParser) closeCall(id string) bool {
	const maxClosedCalls = 65536
	_, pending := p.pendingCalls[id]
	delete(p.pendingCalls, id)
	if len(p.pendingCalls) == 0 || p.wrapperLocation != nil && p.wrapperLocation.id == id {
		p.wrapperLocation = nil
	}
	key := sha256.Sum256([]byte(id))
	if id == "" || p.closedCalls[key] {
		return false
	}
	if len(p.closedCalls) >= maxClosedCalls {
		return pending
	}
	p.closedCalls[key] = true
	return true
}

type codexWrapperLocation struct {
	id, cwd string
}

func (p *codexHistoryParser) bindWrapperCwd(cwd string, resolved bool) {
	if len(p.pendingCalls) > 1 {
		p.wrapperLocation = &codexWrapperLocation{}
		return
	}
	for id, call := range p.pendingCalls {
		if call.Name == "exec" {
			if !resolved {
				cwd = ""
			}
			p.wrapperLocation = &codexWrapperLocation{id: id, cwd: cwd}
		}
	}
}

func (p *codexHistoryParser) placeItem(id, turn, raw string, ts time.Time) (bool, error) {
	accepted := p.acceptCommand(id, turn) && p.closeCall(id)
	cwd, ok := p.resultCwd(raw)
	if p.wrapperLocation == nil && raw != "" && (!ok || cwd != p.cwd) {
		p.bindWrapperCwd(cwd, ok)
	}
	if dest := p.wrapperLocation; dest != nil {
		if raw == "" {
			cwd = dest.cwd
		}
		if dest.cwd == "" || cwd != dest.cwd || len(p.pendingCalls) > 1 {
			dest.cwd, ok = "", false
		}
	}
	if !accepted && ok && cwd == p.cwd {
		return false, nil
	}
	if cwd != p.itemCwd {
		p.singleLocationSince = p.itemSeq
	}
	p.itemSeq++
	p.itemCwd = cwd
	if !accepted || !ok || cwd != p.cwd && len(p.pendingCalls) > 1 {
		p.singleLocationSince = p.itemSeq
	}
	if !accepted || !ok {
		return false, nil
	}
	p.ensureSegment(ts)
	return true, p.selectSegment(cwd)
}

func (p *codexHistoryParser) selectResponseSegment(kind, id string) error {
	cwd := p.cwd
	if kind == "custom_tool_call_output" || kind == "function_call_output" {
		call := p.pendingCalls[id]
		if call.Name == "exec" && call.StartSeq < p.itemSeq {
			if call.StartSeq < p.singleLocationSince {
				p.closeCall(id)
				return nil
			}
			cwd = p.itemCwd
		}
	}
	return p.selectSegment(cwd)
}

func (p *codexHistoryParser) selectSegment(cwd string) error {
	if !p.segStarted || p.segCwd == cwd {
		return nil
	}
	if err := p.flushSegmentWithReset(false); err != nil {
		return err
	}
	p.segCwd = cwd
	return nil
}
