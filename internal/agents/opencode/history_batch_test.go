//go:build historyupload_qa && !windows

package opencode

import (
	"context"
	"errors"
	"io/fs"
	"path/filepath"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
)

func TestHistoryBatchSnapshot(t *testing.T) {
	path := filepath.Join(t.TempDir(), "opencode.db")
	f := seedAllSchemas(t, path)
	defer f.close()
	a := Agent{}
	ids := []string{"ses_old", "ses_new", "ses_both"}
	read := func() agents.HistorySessionSnapshot {
		t.Helper()
		snaps, err := a.StatHistoryBatch(t.Context(), path, ids)
		if err != nil {
			t.Fatal(err)
		}
		for _, id := range ids {
			snap, err := a.StatHistorySession(t.Context(), agents.HistoryFile{Path: path, SessionID: id}, nil)
			if err != nil || snap != snaps[id] {
				t.Fatalf("different snapshot %s err=%v", id, err)
			}
		}
		return snaps["ses_new"]
	}
	before := read()
	f.exec("UPDATE session_v2 SET directory='/repo/z' WHERE id='ses_new'")
	if read().Token == before.Token {
		t.Fatal("same-size location change missed")
	}
	f.exec("UPDATE session_v2 SET time_busy=? WHERE id='ses_new'", time.Now().Add(-time.Minute).UnixMilli())
	if !read().Busy {
		t.Fatal("active session missed")
	}
	f.exec("UPDATE session_v2 SET time_busy=? WHERE id='ses_new'", time.Now().Add(-25*time.Hour).UnixMilli())
	if read().Busy {
		t.Fatal("stale busy indicator")
	}
	f.exec("DELETE FROM session_v2 WHERE id='ses_new'")
	if snaps, err := a.StatHistoryBatch(t.Context(), path, ids); !errors.Is(err, fs.ErrNotExist) || snaps != nil {
		t.Fatal("partial read accepted", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := a.StatHistoryBatch(ctx, path, ids); !errors.Is(err, context.Canceled) {
		t.Fatal("cancellation ignored", err)
	}
}
