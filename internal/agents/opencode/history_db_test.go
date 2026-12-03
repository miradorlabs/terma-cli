//go:build !windows

package opencode

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/session"
)

func dirNames(t *testing.T, dir string) []string {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range ents {
		out = append(out, e.Name())
	}
	return out
}

func busyTimeoutOf(t *testing.T, path string) int {
	t.Helper()
	var ms int
	err := withOpenCodeDB(context.Background(), path, func(tx *sql.Tx) error {
		return tx.QueryRow(`PRAGMA busy_timeout`).Scan(&ms)
	})
	if err != nil {
		t.Fatal(err)
	}
	return ms
}

func simpleV1(f *ocFixture, id, repo string, at int64) {
	f.v1Session(id, "", repo, "Title "+id, at)
	f.v1Msg(id, id+"-u", at+10, userMsg(at+10))
	f.v1Part(id, id+"-u", id+"-p", at+10, obj{"type": "text", "text": "hello " + id})
}

func TestOpenCodeClosedDatabaseIsReadWithoutSidecars(t *testing.T) {
	isolate(t)
	dir := filepath.Join(t.TempDir(), "odd #dir ?with %41 spaces")
	repo := t.TempDir()
	f := newFixture(t, filepath.Join(dir, "opencode.db"), "PRAGMA journal_mode=wal", ddlV1)
	simpleV1(f, "ses_a", repo, t0)
	f.exec(`CREATE VIEW session_v2 AS SELECT * FROM session`)
	f.close()
	if got := dirNames(t, dir); !slices.Equal(got, []string{"opencode.db"}) {
		t.Fatalf("fixture left %v", got)
	}
	t.Setenv("OPENCODE_DB", f.path)
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	files := discover(t, time.UnixMilli(t0+86400000*10), time.Hour)
	if len(files) != 1 || files[0].SessionID != "ses_a" || files[0].CompanionReadError != "" {
		t.Fatalf("files = %+v", files)
	}
	if c := mustRead(t, f.path, "ses_a", nil); len(c.events(promptEvent)) != 1 {
		t.Fatalf("prompts = %d", len(c.events(promptEvent)))
	}
	if got := dirNames(t, dir); !slices.Equal(got, []string{"opencode.db"}) {
		t.Fatalf("reading a closed database left %v", got)
	}
}

func TestOpenCodeReadsRefuseWrites(t *testing.T) {
	dataDir := isolate(t)
	for _, live := range []bool{false, true} {
		f := newFixture(t, filepath.Join(dataDir, fmt.Sprintf("opencode-%v.db", live)), "PRAGMA journal_mode=wal", ddlV1)
		simpleV1(f, "ses_w", t.TempDir(), t0)
		if !live {
			f.close()
		}
		err := withOpenCodeDB(context.Background(), f.path, func(tx *sql.Tx) error {
			if _, err := tx.Exec(`DELETE FROM session`); err == nil {
				t.Errorf("live=%v: a write went through", live)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("live=%v: %v", live, err)
		}
	}
}

func TestOpenCodeLiveDatabaseSeesUncheckpointedRows(t *testing.T) {
	dataDir := isolate(t)
	repo := t.TempDir()
	f := newFixture(t, filepath.Join(dataDir, "opencode.db"), "PRAGMA journal_mode=wal", "PRAGMA wal_autocheckpoint=0", ddlV1)
	simpleV1(f, "ses_live", repo, t0)
	if _, err := os.Stat(f.path + "-wal"); err != nil {
		t.Fatalf("no -wal while the writer is open: %v", err)
	}
	files := discover(t, time.UnixMilli(t0+86400000), time.Hour)
	if len(files) != 1 || files[0].SessionID != "ses_live" {
		t.Fatalf("files = %+v", files)
	}
	if c := mustRead(t, f.path, "ses_live", nil); len(c.events(promptEvent)) != 1 {
		t.Fatal("the live row was not read")
	}
	f.exec(`INSERT INTO message VALUES ('late', 'ses_live', ?, ?, '{}')`, t0+20, t0+20)
}

func TestOpenCodeHotJournalOrEmptyWALUsesTheLivePath(t *testing.T) {
	for _, suffix := range []string{"-wal", "-journal"} {
		t.Run(suffix, func(t *testing.T) {
			dataDir := isolate(t)
			f := newFixture(t, filepath.Join(dataDir, "opencode.db"), ddlV1)
			simpleV1(f, "ses_j", t.TempDir(), t0)
			f.close()
			if err := os.WriteFile(f.path+suffix, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			if got := busyTimeoutOf(t, f.path); got != 2000 {
				t.Fatalf("busy_timeout = %d: the read took the immutable path", got)
			}
			if err := os.Remove(f.path + suffix); err != nil {
				t.Fatal(err)
			}
			if got := busyTimeoutOf(t, f.path); got != 0 {
				t.Fatalf("busy_timeout = %d: a closed database took the live path", got)
			}
		})
	}
}

func TestOpenCodeClosedReadRetriesWhenAWriterStarts(t *testing.T) {
	for _, failFirst := range []bool{false, true} {
		dataDir := isolate(t)
		f := newFixture(t, filepath.Join(dataDir, "opencode.db"), ddlV1)
		simpleV1(f, "ses_r", t.TempDir(), t0)
		f.close()
		calls := 0
		err := withOpenCodeDB(context.Background(), f.path, func(tx *sql.Tx) error {
			calls++
			if calls == 1 {
				if err := os.WriteFile(f.path+"-wal", nil, 0o600); err != nil {
					return err
				}
				if failFirst {
					return errors.New("provisional")
				}
			}
			return nil
		})
		if err != nil || calls != 2 {
			t.Errorf("failFirst=%v: err %v after %d reads", failFirst, err, calls)
		}
	}
}

func TestOpenCodeDatabaseLocationRules(t *testing.T) {
	dataDir := isolate(t)
	repo := t.TempDir()
	realDir := filepath.Join(t.TempDir(), "realDir-data")
	f := newFixture(t, filepath.Join(realDir, "opencode.db"), ddlV1)
	simpleV1(f, "ses_main", repo, t0)
	f.close()
	g := newFixture(t, filepath.Join(realDir, "opencode-beta.db"), ddlV1)
	simpleV1(g, "ses_main", repo, t0+5000)
	simpleV1(g, "ses_beta", repo, t0)
	g.close()
	if err := os.WriteFile(filepath.Join(realDir, "opencode-broken.db"), []byte("not a database at all, just text padding padding"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(dataDir), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realDir, dataDir); err != nil {
		t.Fatal(err)
	}
	now := time.UnixMilli(t0 + 86400000*30)
	files := discover(t, now, time.Hour)
	var ids []string
	for _, hf := range files {
		ids = append(ids, hf.SessionID+"@"+filepath.Base(hf.Path))
		if hf.CompanionReadError != "" && (!session.ValidID(hf.SessionID) || len(hf.SessionID) > 128) {
			t.Errorf("sentinel id %q", hf.SessionID)
		}
	}
	slices.Sort(ids)
	want := []string{dbSentinelID(filepath.Join(realDir, "opencode-broken.db")) + "@opencode-broken.db", "ses_beta@opencode-beta.db", "ses_main@opencode-beta.db"}
	slices.Sort(want)
	if !slices.Equal(ids, want) {
		t.Errorf("discovered %v, want %v", ids, want)
	}

	t.Setenv("OPENCODE_DB", ":memory:")
	if files := discover(t, now, 0); len(files) != 0 {
		t.Errorf(":memory: found %v", files)
	}
	t.Setenv("OPENCODE_DB", "opencode-beta.db")
	if files := discover(t, now, 0); len(files) != 2 {
		t.Errorf("relative OPENCODE_DB found %d", len(files))
	}
	sub := filepath.Join(realDir, "sub")
	if err := os.Symlink(t.TempDir(), sub); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"../escape.db", "sub/opencode.db"} {
		t.Setenv("OPENCODE_DB", bad)
		files := discover(t, now, 0)
		if len(files) > 1 || len(files) == 1 && files[0].CompanionReadError == "" {
			t.Errorf("OPENCODE_DB=%s found %v", bad, files)
		}
	}
	linkDir := filepath.Join(t.TempDir(), "linked")
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPENCODE_DB", filepath.Join(linkDir, "opencode.db"))
	if files := discover(t, now, 0); len(files) != 1 || files[0].SessionID != "ses_main" {
		t.Errorf("absolute OPENCODE_DB through a symlinked folder: %v", files)
	}
	fileLink := filepath.Join(t.TempDir(), "link.db")
	if err := os.Symlink(f.path, fileLink); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPENCODE_DB", fileLink)
	if files := discover(t, now, 0); len(files) != 1 || files[0].CompanionReadError == "" {
		t.Errorf("a symlinked database file must not be read: %v", files)
	}
	if err := os.Symlink(filepath.Join(realDir, "elsewhere"), f.path+"-wal"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPENCODE_DB", f.path)
	if files := discover(t, now, 0); len(files) != 1 || files[0].CompanionReadError == "" {
		t.Errorf("a symlinked sidecar must not be read: %v", files)
	}
}

func TestOpenCodeStatsTheWholeFamilyInOneSnapshot(t *testing.T) {
	dataDir := isolate(t)
	repo := t.TempDir()
	f := newFixture(t, filepath.Join(dataDir, "opencode.db"), ddlV1, ddlV2a, ddlV2bExtra)
	simpleV1(f, "ses_dad", repo, t0)
	f.v1Session("ses_kid", "ses_dad", repo, "kid", t0+100)
	f.v1Msg("ses_kid", "k-u", t0+200, userMsg(t0+200))
	f.exec(`UPDATE part SET time_updated = ? WHERE session_id = 'ses_dad'`, t0+90000)
	f.v2Session("ses_two", "", repo, "two", t0, nil)
	f.v2Msg("ses_two", "msg_1", "user", 1, t0+10, obj{"text": "x"})
	f.close()

	now := time.UnixMilli(t0 + 86400000)
	files := discover(t, now, 0)
	byID := map[string]agents.HistoryFile{}
	for _, hf := range files {
		byID[hf.SessionID] = hf
	}
	if byID["ses_kid"].ParentSessionID != "ses_dad" || !byID["ses_dad"].ModTime.Equal(time.UnixMilli(t0+90000)) {
		t.Fatalf("discovery: %+v", byID)
	}
	ctx := context.Background()
	a := Agent{}
	snap, err := a.StatHistorySession(ctx, byID["ses_kid"], []agents.HistoryFile{byID["ses_dad"]})
	if err != nil || !snap.ModTime.Equal(time.UnixMilli(t0+90000)) || snap.Size != 0 || snap.Busy {
		t.Fatalf("family snapshot = %+v, %v", snap, err)
	}
	solo, _ := a.StatHistorySession(ctx, byID["ses_two"], nil)
	if !solo.ModTime.Equal(byID["ses_two"].ModTime) {
		t.Errorf("discovery and stat disagree: %v vs %v", byID["ses_two"].ModTime, solo.ModTime)
	}

	w := newFixture(t, f.path)
	defer w.close()
	before, _ := a.StatHistorySession(ctx, byID["ses_two"], nil)
	w.exec(`INSERT INTO session_message VALUES ('msg_mv', 'ses_two', 'location-switched', 2, ?, ?, '{}')`, t0+10, t0+10)
	after, _ := a.StatHistorySession(ctx, byID["ses_two"], nil)
	if before.Token == after.Token {
		t.Errorf("a move did not change the token")
	}
	recent := time.Now().Add(-time.Hour).UnixMilli()
	w.exec(`UPDATE session_v2 SET time_busy = ?, time_idle = ? WHERE id = 'ses_two'`, recent, recent-1)
	if busy, _ := a.StatHistorySession(ctx, byID["ses_two"], nil); !busy.Busy {
		t.Errorf("a running turn is not busy")
	}
	stale := time.Now().Add(-25 * time.Hour).UnixMilli()
	w.exec(`UPDATE session_v2 SET time_busy = ?, time_idle = NULL WHERE id = 'ses_two'`, stale)
	if busy, _ := a.StatHistorySession(ctx, byID["ses_two"], nil); busy.Busy {
		t.Errorf("a crashed turn older than a day still counts as busy")
	}
	w.exec(`UPDATE session SET time_compacting = ? WHERE id = 'ses_dad'`, recent)
	if busy, _ := a.StatHistorySession(ctx, byID["ses_kid"], []agents.HistoryFile{byID["ses_dad"]}); !busy.Busy {
		t.Errorf("a compacting parent leaves the family idle")
	}
	w.exec(`DELETE FROM session WHERE id = 'ses_kid'`)
	if _, err := a.StatHistorySession(ctx, byID["ses_kid"], nil); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a deleted session: %v", err)
	}
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := a.StatHistorySession(cctx, byID["ses_dad"], nil); !errors.Is(err, context.Canceled) {
		t.Errorf("a canceled stat: %v", err)
	}
	if err := a.ReadHistory(cctx, byID["ses_dad"], agents.HistoryReadOptions{}, func(agents.HistorySegment) error { return nil }); !errors.Is(err, context.Canceled) {
		t.Errorf("a canceled read: %v", err)
	}
}

func migrateLikeOpenCode241(f *ocFixture, id string, rows []obj) {
	f.exec(`INSERT INTO session_v2 (id, project_id, parent_id, slug, directory, title, version, time_created, time_updated) SELECT id, project_id, parent_id, slug, directory, title, version, time_created, time_updated FROM session WHERE id = ?`, id)
	for seq, r := range rows {
		f.v2Msg(id, r["id"].(string), r["type"].(string), int64(seq), r["at"].(int64), r["data"].(obj))
	}
}

func TestOpenCodeMigratedSessionsPickTheirTables(t *testing.T) {
	dataDir := isolate(t)
	repoA, repoB := t.TempDir(), t.TempDir()
	f := newFixture(t, filepath.Join(dataDir, "opencode.db"), ddlV1, ddlV2a, ddlV2bExtra)
	for _, sid := range []string{"ses_still", "ses_go"} {
		f.v1Session(sid, "", repoA, "Title "+sid, t0)
		f.v1Msg(sid, sid+"-u1", t0+10, userMsg(t0+10))
		f.v1Part(sid, sid+"-u1", sid+"-p1", t0+10, obj{"type": "text", "text": "PROMPT-" + sid})
		f.v1Msg(sid, sid+"-a1", t0+20, asstMsg(sid+"-u1", repoA, t0+20, nil))
		f.v1Part(sid, sid+"-a1", sid+"-q1", t0+21, obj{"type": "tool", "callID": "toolu_1", "tool": "write", "state": obj{"status": "completed", "input": obj{"filePath": "w.go"}, "output": "ok", "time": obj{"start": t0 + 21, "end": t0 + 22}}})
		f.v1Msg(sid, sid+"-u2", t0+30, userMsg(t0+30))
		f.v1Part(sid, sid+"-u2", sid+"-p2", t0+30, obj{"type": "text", "text": "/review expanded", "synthetic": true})
		f.v1Msg(sid, sid+"-a2", t0+35, asstMsg(sid+"-u2", repoA, t0+35, nil))
		f.v1Msg(sid, sid+"-u3", t0+40, userMsg(t0+40))
		f.v1Part(sid, sid+"-u3", sid+"-p3", t0+40, obj{"type": "compaction", "auto": true})
		f.v1Msg(sid, sid+"-a3", t0+50, asstMsg(sid+"-u3", repoB, t0+50, obj{"summary": true}))
		f.v1Part(sid, sid+"-a3", sid+"-q3", t0+51, obj{"type": "text", "text": "SUMMARY"})
		migrateLikeOpenCode241(f, sid, []obj{
			{"id": sid + "-u1", "type": "user", "at": t0 + 10, "data": obj{"text": "PROMPT-" + sid}},
			{"id": sid + "-a1", "type": "assistant", "at": t0 + 20, "data": obj{"model": obj{"id": "m", "providerID": "fake"}, "content": []obj{{"type": "tool", "id": "toolu_1", "name": "write", "state": obj{"status": "completed", "input": obj{"filePath": "w.go"}, "content": []obj{{"type": "text", "text": "ok"}}}}}, "time": obj{"created": t0 + 20, "completed": t0 + 21}}},
			{"id": sid + "-u2", "type": "synthetic", "at": t0 + 30, "data": obj{"text": "/review expanded"}},
			{"id": sid + "-a2", "type": "assistant", "at": t0 + 35, "data": obj{"model": obj{"id": "m"}, "content": []obj{}, "time": obj{"created": t0 + 35, "completed": t0 + 36}}},
			{"id": sid + "-u3", "type": "compaction", "at": t0 + 40, "data": obj{"status": "completed", "reason": "auto", "summary": "SUMMARY"}},
			{"id": sid + "-zz", "type": "system", "at": t0 + 40, "data": obj{"text": "The available tools have changed."}},
		})
	}
	f.exec(`UPDATE session_v2 SET directory = ?, time_updated = time_updated + 5000 WHERE id = 'ses_go'`, repoB)
	f.v2Msg("ses_go", "msg_new_u", "user", 10, t0+6000, obj{"text": "NEW-PROMPT"})
	f.v2Msg("ses_go", "msg_new_a", "assistant", 11, t0+6010, obj{"model": obj{"id": "m"}, "content": []obj{{"type": "text", "text": "NEW-REPLY"}}, "finish": "stop", "time": obj{"created": t0 + 6010, "completed": t0 + 6020}})
	f.close()

	calls := func(c collected) []string {
		var ids []string
		for _, s := range c.spans {
			if s.Name != "execute_tool write" {
				ids = append(ids, attrStr(s.Attributes, "opencode.call.id")+"/"+attrStr(s.Attributes, "opencode.call.kind"))
			}
		}
		slices.Sort(ids)
		return ids
	}
	still := mustRead(t, f.path, "ses_still", nil)
	if len(still.events(promptEvent)) != 2 || !slices.Equal(calls(still), []string{"ses_still-a1/", "ses_still-a2/", "ses_still-a3/compaction"}) {
		t.Errorf("an untouched migrated session reads as 1.x: %d prompts, calls %v", len(still.events(promptEvent)), calls(still))
	}
	for _, s := range still.spans {
		if attrStr(s.Attributes, "opencode.call.id") == "ses_still-a3" {
			if v, ok := attr(s.Attributes, "gen_ai.usage.input_tokens"); !ok || v.GetIntValue() != 10 {
				t.Errorf("a migrated compaction lost its usage: %v", s.Attributes)
			}
		}
	}
	c := mustRead(t, f.path, "ses_go", nil)
	got := map[string][]string{}
	for _, seg := range c.segs {
		for _, rl := range seg.NativeLogs.GetResourceLogs() {
			for _, l := range rl.ScopeLogs[0].LogRecords {
				got[seg.Cwd] = append(got[seg.Cwd], l.Body.GetStringValue())
			}
		}
	}
	if !slices.Equal(got[repoA], []string{"PROMPT-ses_go", ""}) || !slices.Equal(got[repoB], []string{"NEW-PROMPT"}) || len(c.events(titleEvent)) != 0 {
		t.Errorf("resumed migrated prompts = %q, titles %d", got, len(c.events(titleEvent)))
	}
	if ids := calls(c); !slices.Equal(ids, []string{"msg_new_a/", "ses_go-a1/", "ses_go-a2/", "ses_go-a3/compaction"}) {
		t.Errorf("calls = %v", ids)
	}
	if c.toolSpan("ses_go-a1:toolu_1") == nil {
		t.Errorf("the migrated tool lost its 1.x call id")
	}

	w := newFixture(t, f.path)
	w.exec(`UPDATE session_v2 SET time_busy = ? WHERE id = 'ses_still'`, time.Now().Add(-time.Minute).UnixMilli())
	w.close()
	for _, hf := range discover(t, time.Now(), time.Minute) {
		if hf.SessionID == "ses_still" && !hf.Active {
			t.Errorf("a migrated session whose 2.x copy is busy must be active")
		}
	}
}

func TestOpenCodeUndoneMigratedTurnStaysHome(t *testing.T) {
	dataDir := isolate(t)
	repo := t.TempDir()
	f := newFixture(t, filepath.Join(dataDir, "opencode.db"), ddlV1, ddlV2a, ddlV2bExtra)
	f.v1Session("ses_undo", "", repo, "Undo", t0)
	var rows []obj
	for i, tag := range []string{"KEPT", "DISCARDED"} {
		at := t0 + int64(i+1)*100
		u, a := fmt.Sprintf("u%d", i), fmt.Sprintf("a%d", i)
		f.v1Msg("ses_undo", u, at, userMsg(at))
		f.v1Part("ses_undo", u, "p"+u, at, obj{"type": "text", "text": tag + "-PROMPT"})
		f.v1Msg("ses_undo", a, at+10, asstMsg(u, repo, at+10, nil))
		f.v1Part("ses_undo", a, "p"+a, at+11, obj{"type": "text", "text": tag + "-REPLY"})
		f.v1Part("ses_undo", a, "t"+a, at+12, obj{"type": "tool", "callID": "c" + a, "tool": "bash", "state": obj{"status": "completed", "input": obj{}, "output": tag + "-RESULT"}})
		rows = append(rows,
			obj{"id": u, "type": "user", "at": at, "data": obj{"text": tag + "-PROMPT"}},
			obj{"id": a, "type": "assistant", "at": at + 10, "data": obj{"model": obj{"id": "m"}, "content": []obj{{"type": "text", "text": tag + "-REPLY"}}, "time": obj{"created": at + 10, "completed": at + 11}}})
	}
	migrateLikeOpenCode241(f, "ses_undo", rows)
	f.exec(`DELETE FROM session_message WHERE id IN ('u1', 'a1')`)
	f.v2Msg("ses_undo", "msg_rep", "user", 10, t0+9000, obj{"text": "REPLACEMENT-PROMPT"})
	f.close()

	c := mustRead(t, f.path, "ses_undo", nil)
	all := ""
	for _, seg := range c.segs {
		all += seg.NativeTraces.String() + seg.NativeLogs.String()
	}
	for _, want := range []string{"KEPT-PROMPT", "KEPT-REPLY", "KEPT-RESULT", "REPLACEMENT-PROMPT"} {
		if strings.Count(all, want) != 1 {
			t.Errorf("%s sent %d times", want, strings.Count(all, want))
		}
	}
	for _, gone := range []string{"DISCARDED-PROMPT", "DISCARDED-REPLY", "DISCARDED-RESULT"} {
		if strings.Contains(all, gone) {
			t.Errorf("an undone turn went out: %s", gone)
		}
	}
}

func TestOpenCodeUndoEdgesKeepRoutingEvidence(t *testing.T) {
	dataDir := isolate(t)
	repoA, repoB := t.TempDir(), t.TempDir()
	f := newFixture(t, filepath.Join(dataDir, "opencode.db"), ddlV1, ddlV2a, ddlV2bExtra)
	f.v1Session("ses_ms", "", repoA, "Same ms", t0)
	f.v1Msg("ses_ms", "m-u0", t0+100, userMsg(t0+100))
	f.v1Part("ses_ms", "m-u0", "m-p0", t0+100, obj{"type": "text", "text": "KEPT-PROMPT"})
	f.v1Msg("ses_ms", "m-a0", t0+110, asstMsg("m-u0", repoA, t0+110, nil))
	f.v1Msg("ses_ms", "m-u1", t0+110, userMsg(t0+110))
	f.v1Part("ses_ms", "m-u1", "m-p1", t0+110, obj{"type": "text", "text": "DISCARDED-SAME-MS"})
	f.v1Msg("ses_ms", "m-a1", t0+120, asstMsg("m-u1", repoA, t0+120, nil))
	migrateLikeOpenCode241(f, "ses_ms", []obj{
		{"id": "m-u0", "type": "user", "at": t0 + 100, "data": obj{"text": "KEPT-PROMPT"}},
		{"id": "m-a0", "type": "assistant", "at": t0 + 110, "data": obj{"model": obj{"id": "m"}, "content": []obj{}, "time": obj{"created": t0 + 110, "completed": t0 + 111}}},
	})
	f.v2Msg("ses_ms", "msg_rep", "user", 10, t0+9000, obj{"text": "REPLACEMENT"})

	f.v1Session("ses_ev", "", repoA, "SECRET-B-TITLE", t0)
	f.v1Msg("ses_ev", "e-u0", t0+100, userMsg(t0+100))
	f.v1Part("ses_ev", "e-u0", "e-p0", t0+100, obj{"type": "text", "text": "UNANSWERED-B"})
	f.v1Msg("ses_ev", "e-u1", t0+200, userMsg(t0+200))
	f.v1Part("ses_ev", "e-u1", "e-p1", t0+200, obj{"type": "text", "text": "UNDONE-B"})
	f.v1Msg("ses_ev", "e-a1", t0+210, asstMsg("e-u1", repoB, t0+210, nil))
	migrateLikeOpenCode241(f, "ses_ev", []obj{{"id": "e-u0", "type": "user", "at": t0 + 100, "data": obj{"text": "UNANSWERED-B"}}})
	f.v2Msg("ses_ev", "msg_ev_rep", "user", 10, t0+9000, obj{"text": "REPLACEMENT-A"})
	f.close()

	c := mustRead(t, f.path, "ses_ms", nil)
	if s := c.segs[0].NativeLogs.String(); strings.Contains(s, "DISCARDED-SAME-MS") || !strings.Contains(s, "KEPT-PROMPT") {
		t.Errorf("a prompt undone in the same millisecond as the kept reply went out")
	}
	c = mustRead(t, f.path, "ses_ev", nil)
	var bodies []string
	for _, l := range c.logs {
		bodies = append(bodies, l.Body.GetStringValue())
	}
	if !slices.Equal(bodies, []string{"REPLACEMENT-A"}) {
		t.Errorf("a session that visited another repository leaked into this one: %q", bodies)
	}
}

func TestOpenCodeReviewFixes(t *testing.T) {
	dataDir := isolate(t)
	repo := t.TempDir()
	f := newFixture(t, filepath.Join(dataDir, "opencode.db"), ddlV2a, ddlV2bExtra)
	f.v2Session("ses_t", "", repo, "T", t0, nil)
	f.v2Msg("ses_t", "msg_u", "user", 1, t0+10, obj{"text": "go"})
	f.v2Msg("ses_t", "msg_a", "assistant", 2, t0+20, obj{"model": obj{"id": "m"}, "finish": "stop", "time": obj{"created": t0 + 20, "completed": t0 + 900}})
	f.v2Part("ses_t", "msg_a", 0, "tool", "call_p", t0+21, obj{"type": "tool", "id": "call_p", "name": "patch", "state": obj{"status": "completed", "input": obj{}, "content": []obj{}, "metadata": obj{"files": []obj{{"file": "notes.txt", "patch": "Index: " + filepath.Join(repo, "notes.txt") + "\n"}}}}, "time": obj{"created": t0 + 100, "ran": t0 + 516, "completed": t0 + 525}})
	f.close()
	c := mustRead(t, f.path, "ses_t", nil)
	p := c.toolSpan("msg_a:call_p")
	if got := attrStrs(p.Attributes, "opencode.tool.files"); !slices.Equal(got, []string{filepath.Join(repo, "notes.txt")}) {
		t.Errorf("patch files = %v", got)
	}
	if d := (p.EndTimeUnixNano - p.StartTimeUnixNano) / 1_000_000; d != 9 {
		t.Errorf("tool ran %d ms, want 9 (from time.ran)", d)
	}

	v := newFixture(t, filepath.Join(dataDir, "opencode-virtual.db"), `CREATE VIRTUAL TABLE session USING fts5(id, directory)`, `CREATE VIRTUAL TABLE message USING fts5(id, data)`, `CREATE VIRTUAL TABLE part USING fts5(id, data)`)
	v.exec(`INSERT INTO session VALUES ('ses_virtual', ?)`, repo)
	v.close()
	for _, hf := range discover(t, time.UnixMilli(t0+86400000), 0) {
		if hf.SessionID == "ses_virtual" || strings.HasSuffix(hf.Path, "opencode-virtual.db") {
			t.Errorf("a virtual table was queried as a session table: %+v", hf)
		}
	}

	for _, raw := range []string{".", "./", "a/.."} {
		t.Setenv("OPENCODE_DB", raw)
		done := make(chan []agents.HistoryFile, 1)
		go func() { done <- discover(t, time.Now(), 0) }()
		select {
		case files := <-done:
			if len(files) != 1 || files[0].CompanionReadError == "" {
				t.Errorf("OPENCODE_DB=%q found %v", raw, files)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("OPENCODE_DB=%q hangs discovery", raw)
		}
	}
}
