//go:build !windows

package opencode

import (
	"context"
	"database/sql"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/sqliteread"
)

func bulkVsSingle(t *testing.T, path string) map[string]sessionStat {
	t.Helper()
	now := time.UnixMilli(t0 + 3600_000)
	var bulk map[string]sessionStat
	single := map[string]sessionStat{}
	err := sqliteread.Read(context.Background(), path, func(tx *sql.Tx) error {
		schema, err := detectSchema(context.Background(), tx)
		if err != nil {
			return err
		}
		ids, err := listSessionIDs(context.Background(), tx, schema)
		if err != nil {
			return err
		}
		if bulk, err = statAllSessionsTx(context.Background(), tx, schema, ids, now); err != nil {
			return err
		}
		for _, id := range ids {
			st, err := statSessionTx(context.Background(), tx, schema, id, now)
			if err != nil {
				return err
			}
			single[id] = st
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(bulk) != len(single) {
		t.Fatalf("bulk has %d sessions, single %d", len(bulk), len(single))
	}
	for id, want := range single {
		if got := bulk[id]; got != want {
			t.Errorf("%s:\n bulk   %+v\n single %+v", id, got, want)
		}
	}
	return bulk
}

func seedAllSchemas(t *testing.T, path string) *ocFixture {
	f := newFixture(t, path, ddlV1, ddlV2a, ddlV2bExtra)
	f.v1Session("ses_old", "", "/repo/a", "old", t0)
	f.v1Msg("ses_old", "msg_o1", t0+1, userMsg(t0+1))
	f.v1Part("ses_old", "msg_o1", "prt_o1", t0+2, obj{"type": "text", "text": "hi"})
	f.v1Session("ses_empty", "", "/repo/a", "empty", t0)
	f.v2Session("ses_new", "", "/repo/b", "new", t0+10, obj{"fork_session_id": "ses_old", "fork_boundary": `{"seq":2}`})
	f.v2Msg("ses_new", "msg_n1", "user", 1, t0+11, userMsg(t0+11))
	f.v2Msg("ses_new", "msg_mv", "location-switched", 2, t0+12, obj{"location": obj{"directory": "/repo/c"}, "previous": obj{"location": obj{"directory": "/repo/b"}}})
	f.v2Part("ses_new", "msg_n1", 0, "text", "", t0+11, obj{"text": "x"})
	f.v2Session("ses_bare", "ses_new", "/repo/b", "bare", t0+20, nil)
	f.v1Session("ses_both", "", "/repo/a", "both", t0)
	f.v1Msg("ses_both", "msg_b1", t0+1, userMsg(t0+1))
	f.v2Session("ses_both", "", "/repo/a", "both", t0, nil)
	f.v2Msg("ses_both", "msg_b2", "user", 1, t0+50, userMsg(t0+50))
	f.v1Session("ses_both_v1", "", "/repo/a", "both", t0+5000)
	f.v2Session("ses_both_v1", "", "/repo/a", "both", t0, nil)
	return f
}

func TestBulkSessionStatsMatchSingleSessionStats(t *testing.T) {
	for name, ddl := range map[string][]string{
		"v1":        {ddlV1},
		"v2a":       {ddlV2a},
		"v2b":       {ddlV2a, ddlV2bExtra},
		"v2+legacy": nil,
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "opencode.db")
			var f *ocFixture
			if ddl == nil {
				f = seedAllSchemas(t, path)
			} else {
				f = newFixture(t, path, ddl...)
				if name == "v1" {
					f.v1Session("ses_a", "", "/repo/a", "a", t0)
					f.v1Msg("ses_a", "msg_a", t0+1, userMsg(t0+1))
					f.v1Session("ses_b", "ses_a", "/repo/a", "b", t0)
				} else {
					f.v2Session("ses_a", "", "/repo/a", "a", t0, nil)
					f.v2Msg("ses_a", "msg_a", "user", 1, t0+1, userMsg(t0+1))
					f.v2Msg("ses_a", "msg_mv", "location-switched", 2, t0+2, obj{"location": obj{"directory": "/repo/b"}})
					f.v2Session("ses_b", "ses_a", "/repo/a", "b", t0, nil)
				}
			}
			f.close()
			stats := bulkVsSingle(t, path)
			if ddl == nil {
				if stats["ses_both"].mode != "v2+legacy" || stats["ses_both_v1"].mode != "v1" || stats["ses_new"].mode != "v2" {
					t.Errorf("modes = %+v", stats)
				}
			}
		})
	}
}

func TestStatTokenSeesInPlaceLocationSwitchAndForkEdits(t *testing.T) {
	path := filepath.Join(t.TempDir(), "opencode.db")
	f := seedAllSchemas(t, path)
	f.close()
	before := bulkVsSingle(t, path)["ses_new"].token
	edit := func(q string) string {
		t.Helper()
		w := newFixture(t, path)
		w.exec(q)
		w.close()
		return bulkVsSingle(t, path)["ses_new"].token
	}
	moved := edit(`UPDATE session_message SET data = '{"location":{"directory":"/elsewhere"}}' WHERE id = 'msg_mv'`)
	if moved == before {
		t.Error("an in-place location-switched payload edit did not change the token")
	}
	forked := edit(`UPDATE session_v2 SET fork_boundary = '{"seq":9}' WHERE id = 'ses_new'`)
	if forked == moved {
		t.Error("a fork-boundary edit did not change the token")
	}
	parent := edit(`UPDATE session_v2 SET fork_session_id = 'ses_both' WHERE id = 'ses_new'`)
	if parent == forked {
		t.Error("a fork-session edit did not change the token")
	}
}

func TestDiscoveryCarriesTheStatTokenAsCacheToken(t *testing.T) {
	dir := isolate(t)
	f := seedAllSchemas(t, filepath.Join(dir, "opencode.db"))
	f.close()
	files := discover(t, time.UnixMilli(t0+3600_000), 0)
	if len(files) == 0 {
		t.Fatal("nothing discovered")
	}
	seen := map[string]agents.HistoryFile{}
	for _, file := range files {
		if file.CacheToken == "" {
			t.Errorf("%s: empty CacheToken", file.SessionID)
		}
		seen[file.SessionID] = file
	}
	stats := bulkVsSingle(t, filepath.Join(dir, "opencode.db"))
	for id, st := range stats {
		if seen[id].CacheToken != st.token {
			t.Errorf("%s: CacheToken differs from stat token", id)
		}
	}
}

const ddlV2NoSeq = `
CREATE TABLE session_v2 (id text PRIMARY KEY, project_id text NOT NULL, workspace_id text, parent_id text, fork_session_id text, fork_boundary text, slug text NOT NULL, directory text NOT NULL, path text, title text, version text NOT NULL, cost real DEFAULT 0 NOT NULL, time_created integer NOT NULL, time_updated integer NOT NULL, time_idle integer, time_compacting integer, time_archived integer);
CREATE TABLE session_message (id text PRIMARY KEY, session_id text NOT NULL, type text NOT NULL, time_created integer NOT NULL, time_updated integer NOT NULL, data text NOT NULL);`

func TestBulkSessionStatsWithoutAMessageSeqColumn(t *testing.T) {
	for name, ddl := range map[string][]string{
		"empty":    {ddlV2NoSeq},
		"v2":       {ddlV2NoSeq},
		"v1+v2":    {ddlV1, ddlV2NoSeq},
		"v1 empty": {ddlV1, ddlV2NoSeq},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "opencode.db")
			f := newFixture(t, path, ddl...)
			if name == "v2" || name == "v1+v2" {
				f.v2Session("ses_a", "", "/repo/a", "a", t0, nil)
				f.exec(`INSERT INTO session_message VALUES ('msg_a', 'ses_a', 'user', ?, ?, ?)`, t0+1, t0+2, js(userMsg(t0+1)))
				f.exec(`INSERT INTO session_message VALUES ('msg_mv', 'ses_a', 'location-switched', ?, ?, ?)`, t0+3, t0+4, js(obj{"location": obj{"directory": "/repo/b"}}))
			}
			if name == "v1+v2" {
				f.v1Session("ses_old", "", "/repo/a", "old", t0)
				f.v1Msg("ses_old", "msg_o1", t0+1, userMsg(t0+1))
			}
			f.close()
			stats := bulkVsSingle(t, path)
			if name == "v1+v2" && (stats["ses_old"].token == "" || stats["ses_a"].token == "") {
				t.Errorf("stats = %+v, want both sessions read", stats)
			}
			if name == "v2" || name == "v1+v2" {
				if _, err := readAll(t, agents.HistoryFile{SourceSystem: Agent{}.SourceSystem(), SessionID: "ses_a", Path: path}, agents.HistoryReadOptions{IncludeSupplemental: true}); err != nil {
					t.Errorf("reading a session without a seq column: %v", err)
				}
			}
		})
	}
}

func TestNoSeqSwitchAndForkUseMessageOrder(t *testing.T) {
	for _, fork := range []string{"", "through", "before"} {
		t.Run("fork_"+fork, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "opencode.db")
			f := newFixture(t, path, ddlV2NoSeq)
			var extra obj
			if fork != "" {
				extra = obj{"fork_boundary": js(obj{"type": fork, "messageID": map[string]string{"before": "c", "through": "z"}[fork]})}
			}
			f.v2Session("ses_a", "", "/repo/b", "title", t0, extra)
			message := func(id, kind string, at int64, data obj) {
				f.exec(`INSERT INTO session_message VALUES (?, 'ses_a', ?, ?, ?, ?)`, id, kind, at, at, js(data))
			}
			message("c", "user", t0+2, obj{"text": "after"})
			message("b", "location-switched", t0+2, obj{"location": obj{"directory": "/repo/b"}, "previous": obj{"location": obj{"directory": "/repo/a"}}})
			message("z", "user", t0+1, obj{"text": "before"})
			f.close()
			want := []ocSegShape{{"/repo/a", 1}, {"/repo/b", 1}}
			if fork != "" {
				want = want[1:]
			}
			for _, scan := range []bool{true, false} {
				shapes := readOpenCodeShapes(t, path, "ses_a", agents.HistoryReadOptions{ScanOnly: scan})
				if !slices.Equal(shapes, want) {
					t.Errorf("scan=%t: got %v, want %v", scan, shapes, want)
				}
			}
			prompts := mustRead(t, path, "ses_a", nil).events(promptEvent)
			if len(prompts) != len(want) || prompts[len(prompts)-1].Body.GetStringValue() != "after" || fork == "" && prompts[0].Body.GetStringValue() != "before" {
				t.Errorf("wrong prompts: %v", prompts)
			}
		})
	}
}

func TestMessageOnlyPartsInvalidateSessionStats(t *testing.T) {
	dir := isolate(t)
	path := filepath.Join(dir, "opencode.db")
	f := newFixture(t, path, ddlV2a, `CREATE TABLE session_part (message_id text NOT NULL, ordinal integer NOT NULL, type text NOT NULL, time_created integer NOT NULL, time_updated integer NOT NULL, data text NOT NULL, PRIMARY KEY (message_id, ordinal))`)
	f.v2Session("ses_a", "", "/repo/a", "", t0, nil)
	f.v2Msg("ses_a", "msg_a", "assistant", 1, t0+1, obj{"finish": "stop"})
	f.v2Session("ses_b", "", "/repo/b", "", t0, nil)
	f.close()
	before := bulkVsSingle(t, path)
	if len(mustRead(t, path, "ses_a", nil).spans) != 0 {
		t.Fatal("unexpected assistant before part was written")
	}
	w := newFixture(t, path)
	at := t0 + 3600_000
	w.exec(`INSERT INTO session_part VALUES ('msg_a',0,'text',?,?,?)`, at, at, js(obj{"text": "late reply"}))
	w.close()
	after := bulkVsSingle(t, path)
	if after["ses_a"].token == before["ses_a"].token || after["ses_a"].modTime != at || after["ses_b"] != before["ses_b"] {
		t.Errorf("incorrect part association: before=%+v after=%+v", before, after)
	}
	files := discover(t, time.UnixMilli(at+1), time.Minute)
	if len(files) != 2 || files[0].Active || !files[1].Active || len(mustRead(t, path, "ses_a", nil).spans) != 1 {
		t.Errorf("missing or misrouted late reply: %+v", files)
	}
}
