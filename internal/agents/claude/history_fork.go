package claude

import (
	"encoding/json"
	"time"
)

type claudeHeldPrompt struct {
	sid      string
	uuid     string
	promptID string
	text     string
	ts       time.Time
	cwd      string
	branch   string
}

func (p *claudeHistoryParser) copiedFromOtherSession(rec *claudeTranscriptLine) bool {
	return p.otherSession(rec.SessionID) || p.otherSession(rec.RequestSessionID) || p.forkedFromOtherSession(rec)
}

func (p *claudeHistoryParser) forkedFromOtherSession(rec *claudeTranscriptLine) bool {
	if len(rec.ForkedFrom) == 0 {
		return false
	}
	var origin struct {
		SessionID string `json:"sessionId"`
	}
	_ = json.Unmarshal(rec.ForkedFrom, &origin)
	return p.otherSession(origin.SessionID)
}

func (p *claudeHistoryParser) otherSession(id string) bool {
	return id != "" && p.sessionID != "" && id != p.sessionID
}

func (p *claudeHistoryParser) skipCopiedLine(rec *claudeTranscriptLine) {
	if rec.Type != "assistant" {
		return
	}
	p.held = nil
	p.promptID = ""
	p.unmarkedCopies = !p.forkedFromOtherSession(rec) && !p.otherSession(rec.SessionID)
}

func (p *claudeHistoryParser) emitUserPrompt(rec *claudeTranscriptLine, sid, agentID, text string, ts time.Time) error {
	if agentID != "" {
		return nil
	}
	h := claudeHeldPrompt{sid: sid, uuid: rec.UUID, promptID: p.promptID, text: text, ts: ts, cwd: rec.Cwd, branch: rec.GitBranch}
	if p.native {
		return p.appendHeldPrompt(h)
	}
	p.held = append(p.held, h)
	return nil
}

func (p *claudeHistoryParser) startNativeTurns() error {
	if p.native {
		return nil
	}
	p.native = true
	return p.releaseHeldPrompts()
}

func (p *claudeHistoryParser) releaseHeldPrompts() error {
	held := p.held
	p.held = nil
	if p.unmarkedCopies && len(held) > 1 {
		held = held[len(held)-1:]
	}
	for _, h := range held {
		if err := p.appendHeldPrompt(h); err != nil {
			return err
		}
	}
	return nil
}

func (p *claudeHistoryParser) appendHeldPrompt(h claudeHeldPrompt) error {
	if err := p.emitPromptSkills(h.cwd, h.branch, h.sid, "", h.promptID, h.text, h.ts); err != nil {
		return err
	}
	return p.appendToSegment(h.cwd, h.branch, p.makeUserPromptRecord(h.sid, h.uuid, h.promptID, h.text, h.ts))
}
