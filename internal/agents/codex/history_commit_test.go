package codex

import (
	"slices"
	"testing"
	"time"
)

func TestHistoryCommitMove(t *testing.T) {
	p := codexHistoryParser{cwd: t.TempDir(), sessionID: "s"}
	raw := []byte(`{"item":{"changes":{"old.txt":{"type":"update","move_path":"new.txt"}}}}`)
	for _, status := range []string{"failed", "completed"} {
		if err := p.emitFileChange(raw, status, status, codexPendingCall{}, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	if len(p.segGit) != 1 || !slices.Equal(p.segGit[0].Edits, []string{"old.txt", "new.txt"}) {
		t.Fatalf("edits: %+v", p.segGit)
	}
}
