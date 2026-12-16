package claude

import (
	"context"
	"time"
)

func (p *claudeHistoryParser) readFile(ctx context.Context, path, defaultAgentID string) error {
	if err := p.flushPendingCall(); err != nil {
		return err
	}
	if err := p.releaseHeldPrompts(); err != nil {
		return err
	}
	if defaultAgentID != "" {
		if err := p.flushSegment(); err != nil {
			return err
		}
	}
	p.promptID = ""
	clear(p.pendingCmd)
	clear(p.afterCaveat)
	return readJSONLLines(ctx, path, p.observeFile, func(line []byte) error {
		return p.handleLine(line, defaultAgentID)
	})
}

func (p *claudeHistoryParser) finish() error {
	if err := p.flushPendingCall(); err != nil {
		return err
	}
	if err := p.releaseHeldPrompts(); err != nil {
		return err
	}
	return p.flushSegment()
}

func (p *claudeHistoryParser) checkRecord(rec *claudeTranscriptLine) {
	if p.onLoss == nil {
		return
	}
	switch rec.Type {
	case "user", "assistant":
		if rec.SessionID != p.sessionID || parseClaudeTime(rec.Timestamp).IsZero() {
			p.onLoss()
		}
	case "api-request", "system":
	default:
		p.onLoss()
	}
}

func (p *claudeHistoryParser) checkTool(rec *claudeTranscriptLine, blk claudeContentBlock, ok bool, ts time.Time) {
	if p.onLoss != nil && (!ok || blk.Content > 0) {
		p.onLoss()
	}
	if ok && p.activity != nil {
		p.activity(rec.Cwd, ts)
	}
}
