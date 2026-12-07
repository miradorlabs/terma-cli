package claude

import (
	"encoding/json"
	"time"

	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
)

type claudeHeldPrompt struct {
	cwd    string
	branch string
	lr     *logspb.LogRecord
}

func (p *claudeHistoryParser) copiedFromOtherSession(rec *claudeTranscriptLine) bool {
	if p.otherSession(rec.SessionID) || p.otherSession(rec.RequestSessionID) {
		return true
	}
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

func (p *claudeHistoryParser) holdUserPrompt(rec *claudeTranscriptLine, sid, agentID, text string, ts time.Time) {
	if agentID != "" {
		return
	}
	p.held = append(p.held, claudeHeldPrompt{
		cwd:    rec.Cwd,
		branch: rec.GitBranch,
		lr:     p.makeUserPromptRecord(sid, rec.UUID, p.promptID, text, ts),
	})
}

func (p *claudeHistoryParser) releaseHeldPrompts() error {
	held := p.held
	p.held = nil
	for _, h := range held {
		if err := p.appendToSegment(h.cwd, h.branch, h.lr); err != nil {
			return err
		}
	}
	return nil
}
