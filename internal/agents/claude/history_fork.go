package claude

import (
	"encoding/json"
	"time"

	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
)

type claudeHeldPrompt struct {
	sid      string
	uuid     string
	promptID string
	text     string
	ts       time.Time
	cwd      string
	branch   string
	skills   []string
	skipEmit bool
}

type claudeHeldSupp struct {
	cwd          string
	branch       string
	lr           *logspb.LogRecord
	afterPrompt  int
	isCompaction bool
}

func claudeCopiedFromOtherSession(sessionID, recSessionID, reqSessionID string, forkedFrom json.RawMessage) bool {
	return claudeOtherSession(sessionID, recSessionID) || claudeOtherSession(sessionID, reqSessionID) || claudeForkedFromOtherSession(sessionID, forkedFrom)
}

func claudeForkedFromOtherSession(sessionID string, forkedFrom json.RawMessage) bool {
	if len(forkedFrom) == 0 {
		return false
	}
	var origin struct {
		SessionID string `json:"sessionId"`
	}
	_ = json.Unmarshal(forkedFrom, &origin)
	return claudeOtherSession(sessionID, origin.SessionID)
}

func claudeOtherSession(sessionID, id string) bool {
	return id != "" && sessionID != "" && id != sessionID
}

func (p *claudeHistoryParser) copiedFromOtherSession(rec *claudeTranscriptLine) bool {
	return claudeCopiedFromOtherSession(p.sessionID, rec.SessionID, rec.RequestSessionID, rec.ForkedFrom)
}

func (p *claudeHistoryParser) forkedFromOtherSession(rec *claudeTranscriptLine) bool {
	return claudeForkedFromOtherSession(p.sessionID, rec.ForkedFrom)
}

func (p *claudeHistoryParser) otherSession(id string) bool {
	return claudeOtherSession(p.sessionID, id)
}

func (p *claudeHistoryParser) skipCopiedLine(rec *claudeTranscriptLine) {
	clear(p.afterCaveat)
	if rec.Type != "assistant" {
		return
	}
	p.held = nil
	p.heldSupp = nil
	p.promptID = ""
	clear(p.pendingCmd)
	p.unmarkedCopies = !p.forkedFromOtherSession(rec) && !p.otherSession(rec.SessionID)
	if p.unmarkedCopies && p.onLoss != nil {
		p.onLoss()
	}
}

func (p *claudeHistoryParser) emitUserPrompt(rec *claudeTranscriptLine, sid, agentID string, row claudeUserRow, ts time.Time) error {
	if p.activity != nil {
		p.activity(rec.Cwd, ts)
	}
	if row.cmdName != "" {
		if p.pendingCmd == nil {
			p.pendingCmd = map[string]string{}
		}
		p.pendingCmd[agentID] = row.cmdName
	} else {
		delete(p.pendingCmd, agentID)
	}
	if agentID != "" {
		return nil
	}
	text := row.displayText
	if p.scanOnly {
		text = ""
	}
	h := claudeHeldPrompt{sid: sid, uuid: rec.UUID, promptID: p.promptID, text: text, ts: ts, cwd: rec.Cwd, branch: rec.GitBranch, skills: row.skills}
	if p.native {
		return p.appendHeldPrompt(h)
	}
	p.held = append(p.held, h)
	return nil
}

func (p *claudeHistoryParser) holdBuiltinTurn(agentID string) {
	delete(p.pendingCmd, agentID)
	if agentID == "" && !p.native {
		p.held = append(p.held, claudeHeldPrompt{skipEmit: true})
	}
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
	heldSupp := p.heldSupp
	p.heldSupp = nil
	origLen := len(held)
	minAfter := origLen
	if origLen == 1 {
		minAfter = 0
	}
	if p.unmarkedCopies {
		if origLen > 1 {
			held = held[origLen-1:]
		}
		if !p.native {
			heldSupp = nil
		}
	}
	for _, s := range heldSupp {
		if p.unmarkedCopies && (s.isCompaction || origLen == 0 || s.afterPrompt < minAfter) {
			continue
		}
		if err := p.appendSupplemental(s.cwd, s.branch, s.lr); err != nil {
			return err
		}
	}
	for _, h := range held {
		if err := p.appendHeldPrompt(h); err != nil {
			return err
		}
	}
	return nil
}

func (p *claudeHistoryParser) appendHeldPrompt(h claudeHeldPrompt) error {
	if h.skipEmit {
		return nil
	}
	if err := p.emitSkillNames(h.cwd, h.branch, h.sid, "", h.promptID, h.skills, h.ts, false); err != nil {
		return err
	}
	if p.scanOnly {
		return p.appendToSegment(h.cwd, h.branch, nil)
	}
	return p.appendToSegment(h.cwd, h.branch, p.makeUserPromptRecord(h.sid, h.uuid, h.promptID, h.text, h.ts))
}
