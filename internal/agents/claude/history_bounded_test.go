package claude

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/agents"
)

func TestClaudeReadHistoryFailsClosedOnAnOversizedLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.jsonl")
	body := `{"type":"user","sessionId":"s","message":{"role":"user","content":"hi"}}` + "\n" +
		`{"type":"assistant","message":{"content":"` + string(bytes.Repeat([]byte("a"), claudeLineMax)) + `"}}` + "\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	err := Agent{}.ReadHistory(context.Background(), agents.HistoryFile{SourceSystem: claudeSourceSystem, SessionID: "s", Path: path}, agents.HistoryReadOptions{}, func(agents.HistorySegment) error { return nil })
	if !errors.Is(err, errLineTooLong) {
		t.Fatalf("err = %v, want errLineTooLong", err)
	}
}

func TestClaudePeekSessionIDStopsAtAnOversizedHeader(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.jsonl")
	body := `{"pad":"` + string(bytes.Repeat([]byte("a"), claudePeekLineMax)) + `"}` + "\n" + `{"sessionId":"real-id"}` + "\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := peekClaudeSessionID(path); got != "" {
		t.Errorf("peek = %q, want nothing past an oversized line", got)
	}
}

func TestHistoryEnvKeysNameTheConfigDir(t *testing.T) {
	var r agents.HistoryEnvReporter = Agent{}
	if keys := r.HistoryEnvKeys(); len(keys) != 1 || keys[0] != "CLAUDE_CONFIG_DIR" {
		t.Errorf("keys = %v", keys)
	}
}
