package hookrun

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/session"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

func AgentAttrs(attrs map[string]any, id, kind string) map[string]any {
	if !session.ValidID(id) {
		return attrs
	}
	attrs[semconv.TermaAgentIDKey] = id
	if ShortLabel(kind) {
		attrs[semconv.GenAIAgentNameKey] = kind
	}
	return attrs
}

func ShortLabel(v string) bool {
	return v != "" && len(v) <= 128 && !strings.ContainsAny(v, "\r\n")
}

func SubagentType(kind string) string {
	if ShortLabel(kind) {
		return kind
	}
	return "subagent"
}

func SubagentEvidencePath(stateDir, dir, sessionID, agentID string) string {
	return filepath.Join(stateDir, dir, EvidenceID(sessionID+"\x00"+agentID)+".json")
}

func (e Env) RememberSubagent(dir, sessionID, agentID string) {
	if e.Spool == nil {
		return
	}
	path := SubagentEvidencePath(e.StateDir, dir, sessionID, agentID)
	err := os.MkdirAll(filepath.Dir(path), 0o700)
	if err == nil {
		err = WriteState(path, []byte("{}\n"))
	}
	if err != nil {
		e.Logf("record subagent launch: %v", err)
	}
}

func (e Env) KnownSubagent(dir, sessionID, agentID string) bool {
	info, err := os.Lstat(SubagentEvidencePath(e.StateDir, dir, sessionID, agentID))
	return err == nil && info.Mode().IsRegular() && !info.ModTime().Before(e.Time().Add(-spool.MaxAge))
}

func (e Env) PruneSubagents(dir string) {
	PruneState(filepath.Join(e.StateDir, dir), e.Time().Add(-spool.MaxAge))
}
