package codex

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
)

func writeCodexRollout(t *testing.T, home, name, body string, mode os.FileMode) string {
	t.Helper()
	full := filepath.Join(home, "sessions", "2026", "11", "20", name)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
	if err := os.Chtimes(full, old, old); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(full, mode); err != nil {
		t.Fatal(err)
	}
	return full
}

func codexMetaLine(id, parent string) string {
	source := `"cli"`
	if parent != "" {
		source = `{"subagent":{"thread_spawn":{"parent_thread_id":"` + parent + `"}}}`
	}
	return `{"timestamp":"2026-11-20T10:00:00.000Z","type":"session_meta","payload":{"id":"` + id + `","cwd":"/work/a","source":` + source + `}}` + "\n"
}

func TestCodexUnreadableRolloutTaintsOnlyItselfAndOrphans(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a file this user cannot read")
	}
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	healthy := "11111111-1111-1111-1111-111111111111"
	orphan := "22222222-2222-2222-2222-222222222222"
	locked := "33333333-3333-3333-3333-333333333333"
	writeCodexRollout(t, home, "rollout-2026-11-20T10-00-00-"+healthy+".jsonl", codexMetaLine(healthy, ""), 0o600)
	writeCodexRollout(t, home, "rollout-2026-11-20T10-00-00-"+orphan+".jsonl", codexMetaLine(orphan, "44444444-4444-4444-4444-444444444444"), 0o600)
	lockedPath := writeCodexRollout(t, home, "rollout-2026-11-20T10-00-00-"+locked+".jsonl", codexMetaLine(locked, ""), 0)
	badPath := writeCodexRollout(t, home, "rollout-not valid.jsonl", "x\n", 0)
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	files, err := (Agent{}).DiscoverHistory(context.Background(), agents.HistoryDiscoverOptions{Now: now, ActiveWindow: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]agents.HistoryFile{}
	sentinels := 0
	for _, f := range files {
		byID[f.SessionID] = f
		if strings.HasPrefix(f.SessionID, "unreadable-") {
			sentinels++
			if f.CompanionReadError != badPath || f.Active || f.OutsideSince {
				t.Errorf("sentinel = %+v, want it to name %s", f, badPath)
			}
		}
	}
	if got := byID[healthy].CompanionReadError; got != "" {
		t.Errorf("healthy session tainted by %q", got)
	}
	if got := byID[locked].CompanionReadError; got != lockedPath {
		t.Errorf("locked session CompanionReadError = %q, want %q", got, lockedPath)
	}
	if got := byID[orphan].CompanionReadError; got != lockedPath && got != badPath {
		t.Errorf("orphan CompanionReadError = %q, want an unreadable path", got)
	}
	if sentinels != 1 {
		t.Errorf("sentinels = %d, want 1", sentinels)
	}
}

func TestCodexReadHistoryFailsClosedOnAnOversizedLine(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	id := "55555555-5555-5555-5555-555555555555"
	body := codexMetaLine(id, "") + `{"type":"response_item","payload":{"text":"` + string(bytes.Repeat([]byte("a"), codexLineMax)) + `"}}` + "\n"
	path := writeCodexRollout(t, home, "rollout-2026-11-20T10-00-00-"+id+".jsonl", body, 0o600)
	err := (Agent{}).ReadHistory(context.Background(), agents.HistoryFile{SourceSystem: codexSourceSystem, SessionID: id, Path: path}, agents.HistoryReadOptions{MetadataOnly: true}, func(agents.HistorySegment) error { return nil })
	if !errors.Is(err, errLineTooLong) {
		t.Fatalf("err = %v, want errLineTooLong", err)
	}
}
