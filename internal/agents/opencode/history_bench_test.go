//go:build !windows

package opencode

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
)

func seedLargeDB(t *testing.T, path string, sessions, turns, blob int) {
	t.Helper()
	f := newFixture(t, path, "PRAGMA journal_mode=wal", ddlV1, ddlV2a, ddlV2bExtra)
	big := strings.Repeat("x", blob)
	f.exec("BEGIN")
	for s := range sessions {
		sid := fmt.Sprintf("ses_%03d", s)
		parent := ""
		if s%10 != 0 {
			parent = fmt.Sprintf("ses_%03d", s-s%10)
		}
		at := t0 + int64(s)*1_000_000
		if s%2 == 0 {
			f.v1Session(sid, parent, "/repo", "Title", at)
		} else {
			f.v2Session(sid, parent, "/repo", "Title", at, nil)
		}
		for n := range turns {
			mt := at + int64(n)*100
			if s%2 == 0 {
				f.v1Msg(sid, fmt.Sprintf("%s-u%d", sid, n), mt, userMsg(mt))
				f.v1Part(sid, fmt.Sprintf("%s-u%d", sid, n), fmt.Sprintf("%s-pu%d", sid, n), mt, obj{"type": "text", "text": "prompt"})
				f.v1Msg(sid, fmt.Sprintf("%s-a%d", sid, n), mt+1, asstMsg(fmt.Sprintf("%s-u%d", sid, n), "/repo", mt+1, nil))
				f.v1Part(sid, fmt.Sprintf("%s-a%d", sid, n), fmt.Sprintf("%s-pt%d", sid, n), mt+2, obj{"type": "tool", "callID": "c", "tool": "bash", "state": obj{"status": "completed", "input": obj{"command": "ls"}, "output": big}})
				continue
			}
			f.v2Msg(sid, fmt.Sprintf("%s-u%d", sid, n), "user", int64(2*n), mt, obj{"text": "prompt"})
			f.v2Msg(sid, fmt.Sprintf("%s-a%d", sid, n), "assistant", int64(2*n+1), mt+1, obj{"model": obj{"id": "m"}, "finish": "stop", "time": obj{"created": mt + 1, "completed": mt + 2}})
			f.v2Part(sid, fmt.Sprintf("%s-a%d", sid, n), 0, "tool", "c", mt+2, obj{"type": "tool", "id": "c", "name": "shell", "state": obj{"status": "completed", "input": obj{}, "content": []obj{{"type": "text", "text": big}}}})
		}
	}
	f.exec("COMMIT")
	f.close()
}

func TestOpenCodeLargeDatabaseStaysFast(t *testing.T) {
	if os.Getenv("TERMA_OPENCODE_BIG_DB") == "" {
		t.Skip("set TERMA_OPENCODE_BIG_DB=1 to build a ~200 MB synthetic database")
	}
	dataDir := isolate(t)
	path := filepath.Join(dataDir, "opencode.db")
	start := time.Now()
	seedLargeDB(t, path, 100, 100, 20_000)
	w := newFixture(t, path, "PRAGMA wal_autocheckpoint=0")
	for i := range 2000 {
		w.v1Msg("ses_002", fmt.Sprintf("churn-%d", i), t0+3_000_000+int64(i), userMsg(t0+3_000_000+int64(i)))
	}
	fi, _ := os.Stat(path)
	wal, _ := os.Stat(path + "-wal")
	t.Logf("seeded %d MB (+%d MB wal) in %v", fi.Size()>>20, func() int64 {
		if wal == nil {
			return 0
		}
		return wal.Size() >> 20
	}(), time.Since(start))
	ctx := context.Background()
	start = time.Now()
	files := discover(t, time.UnixMilli(t0+400_000_000), time.Hour)
	t.Logf("DiscoverHistory: %d sessions in %v", len(files), time.Since(start))
	byID := map[string]agents.HistoryFile{}
	for _, f := range files {
		byID[f.SessionID] = f
	}
	var kids []agents.HistoryFile
	for _, f := range files {
		if f.ParentSessionID == "ses_000" {
			kids = append(kids, f)
		}
	}
	var worst time.Duration
	for range 20 {
		s := time.Now()
		if _, err := (Agent{}).StatHistorySession(ctx, byID["ses_000"], kids); err != nil {
			t.Fatal(err)
		}
		worst = max(worst, time.Since(s))
	}
	t.Logf("StatHistorySession (family of %d): worst of 20 = %v", len(kids)+1, worst)
	if worst > 50*time.Millisecond {
		t.Errorf("batched stat took %v, budget 50ms", worst)
	}
	var ms runtime.MemStats
	start = time.Now()
	for _, id := range []string{"ses_000", "ses_001"} {
		c := mustRead(t, path, id, nil)
		for _, seg := range c.segs {
			checkSegment(t, seg)
		}
	}
	runtime.ReadMemStats(&ms)
	t.Logf("pass 1 + pass 2 of two sessions: %v, heap in use %d MB", time.Since(start), ms.HeapInuse>>20)
}
