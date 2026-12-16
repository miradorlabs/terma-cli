package codex

import (
	"crypto/sha256"
	"encoding/json"
)

func (p *codexHistoryParser) acceptCommand(id, turn, cwd string) bool {
	if turn != "" && turn != p.turnID {
		return false
	}
	if !p.multiCwd {
		return true
	}
	if cwd != "" && !sameCodexCwd(codexNormalizeCwd(cwd, ""), p.cwd) {
		return false
	}
	_, pending := p.pendingCalls[id]
	return pending || turn != "" && !p.turnMoved
}

func (p *codexHistoryParser) retireCalls() {
	for id := range p.pendingCalls {
		p.closeCall(id)
	}
}

func (p *codexHistoryParser) closeCall(id string) bool {
	const maxClosedCalls = 65536
	_, pending := p.pendingCalls[id]
	delete(p.pendingCalls, id)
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

type codexRolloutLine struct {
	Timestamp string          `json:"timestamp"`
	Type      string          `json:"type"`
	Payload   json.RawMessage `json:"payload"`
}
