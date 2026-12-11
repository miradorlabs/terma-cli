package codex

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/internal/t3state"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

func writeCodexStateDB(t *testing.T, home, filename string, rows []struct {
	ID        string
	Name      sql.NullString
	Title     string
	UpdatedAt int64
}) {
	t.Helper()
	dbPath := filepath.Join(home, filename)
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec(`
		CREATE TABLE IF NOT EXISTS threads (
			id TEXT PRIMARY KEY,
			name TEXT,
			title TEXT NOT NULL,
			updated_at INTEGER NOT NULL
		);
	`); err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if _, err := db.Exec(`INSERT OR REPLACE INTO threads (id, name, title, updated_at) VALUES (?, ?, ?, ?)`, r.ID, r.Name, r.Title, r.UpdatedAt); err != nil {
			t.Fatal(err)
		}
	}
}

func writeCodexT3StateDB(t *testing.T, t3Home, nativeID, title, updatedAt string) {
	t.Helper()
	userdata := filepath.Join(t3Home, "userdata")
	if err := os.MkdirAll(userdata, 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(userdata, "statev2.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec(`
		CREATE TABLE IF NOT EXISTS orchestration_v2_projection_threads (
			thread_id TEXT PRIMARY KEY,
			title TEXT NOT NULL,
			updated_at TEXT NOT NULL,
			deleted_at TEXT
		);
		CREATE TABLE IF NOT EXISTS orchestration_v2_projection_provider_threads (
			provider_thread_id TEXT PRIMARY KEY,
			thread_id TEXT NOT NULL,
			payload_json TEXT NOT NULL,
			updated_at TEXT NOT NULL
		);
	`); err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(map[string]any{
		"nativeThreadRef": map[string]any{"nativeId": nativeID},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT OR REPLACE INTO orchestration_v2_projection_threads (thread_id, title, updated_at, deleted_at) VALUES ('t1', ?, ?, NULL)`, title, updatedAt); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT OR REPLACE INTO orchestration_v2_projection_provider_threads (provider_thread_id, thread_id, payload_json, updated_at) VALUES ('pt1', 't1', ?, ?)`, string(payload), updatedAt); err != nil {
		t.Fatal(err)
	}
}

func TestCodexTitleFallbacksAndPriority(t *testing.T) {
	env := fundingEnv(t)
	routeCodex(t, &env)
	codexDir := os.Getenv("CODEX_HOME")
	t3Dir := os.Getenv("T3CODE_HOME")
	hookNow := time.Date(2026, 9, 27, 13, 0, 0, 0, time.UTC)
	env.Now = hookNow

	writeCodexStateDB(t, codexDir, "state_5.sqlite", []struct {
		ID        string
		Name      sql.NullString
		Title     string
		UpdatedAt int64
	}{{
		ID:        replySession,
		Title:     "First user prompt should never become a session title",
		UpdatedAt: time.Date(2026, 9, 27, 12, 0, 0, 0, time.UTC).Unix(),
	}})

	if titles := stopCodexTitles(t, env); len(titles) != 0 {
		t.Fatalf("threads.title without threads.name must emit no title, got %+v", titles)
	}

	writeCodexT3StateDB(t, t3Dir, replySession, "Fix Codex and Antigravity titles", "2026-09-27T12:10:00.000Z")
	titles := stopCodexTitles(t, env)
	if len(titles) != 1 {
		t.Fatalf("expected T3 title when threads.name is empty, got %+v", titles)
	}
	if got := titles[0].Attrs[semconv.TermaSessionTitleKey]; got != "Fix Codex and Antigravity titles" {
		t.Fatalf("T3 title = %v, want %q", got, "Fix Codex and Antigravity titles")
	}
	if got := titles[0].Attrs[semconv.TermaEvidenceSourceKey]; got != t3state.EvidenceSource {
		t.Fatalf("T3 source = %v, want %q", got, t3state.EvidenceSource)
	}
	if !titles[0].Time.Equal(time.Date(2026, 9, 27, 12, 10, 0, 0, time.UTC)) {
		t.Fatalf("first emit should keep source UpdatedAt, got %v", titles[0].Time)
	}

	if again := stopCodexTitles(t, env); len(again) != 0 {
		t.Fatalf("expected identical T3 title to be deduplicated, got %+v", again)
	}

	writeCodexStateDB(t, codexDir, "state_6.sqlite", []struct {
		ID        string
		Name      sql.NullString
		Title     string
		UpdatedAt int64
	}{{
		ID:        "019c0de0-0000-7000-8000-000000000000",
		Name:      sql.NullString{String: "Other thread", Valid: true},
		Title:     "Other prompt",
		UpdatedAt: time.Date(2026, 9, 27, 12, 1, 0, 0, time.UTC).Unix(),
	}})
	writeCodexStateDB(t, codexDir, "state_5.sqlite", []struct {
		ID        string
		Name      sql.NullString
		Title     string
		UpdatedAt int64
	}{{
		ID:        replySession,
		Name:      sql.NullString{String: "Older DB explicit name", Valid: true},
		Title:     "Raw prompt",
		UpdatedAt: time.Date(2026, 9, 27, 12, 20, 0, 0, time.UTC).Unix(),
	}})
	env.Now = hookNow.Add(time.Minute)
	titles = stopCodexTitles(t, env)
	if len(titles) != 1 {
		t.Fatalf("expected state DB threads.name (from older DB version when absent from newer) to beat T3 title, got %+v", titles)
	}
	if got := titles[0].Attrs[semconv.TermaSessionTitleKey]; got != "Older DB explicit name" {
		t.Fatalf("DB name = %v, want %q", got, "Older DB explicit name")
	}
	if got := titles[0].Attrs[semconv.TermaEvidenceSourceKey]; got != sourceCodexStateDB {
		t.Fatalf("DB name source = %v, want %q", got, sourceCodexStateDB)
	}
	if !titles[0].Time.Equal(env.Now) {
		t.Fatalf("replacement emit must be stamped at now (%v), got %v", env.Now, titles[0].Time)
	}

	titleIndex(t, titleLine(replySession, "Explicit index title", "2026-09-27T12:15:00Z"))
	env.Now = hookNow.Add(2 * time.Minute)
	titles = stopCodexTitles(t, env)
	if len(titles) != 1 {
		t.Fatalf("expected session_index to beat state DB threads.name even when index updated_at is older, got %+v", titles)
	}
	if got := titles[0].Attrs[semconv.TermaSessionTitleKey]; got != "Explicit index title" {
		t.Fatalf("index title = %v, want %q", got, "Explicit index title")
	}
	if got := titles[0].Attrs[semconv.TermaEvidenceSourceKey]; got != sourceCodexSessionIndex {
		t.Fatalf("index source = %v, want %q", got, sourceCodexSessionIndex)
	}
	if !titles[0].Time.Equal(env.Now) {
		t.Fatalf("higher-priority replacement with older UpdatedAt must be stamped at now (%v), got %v", env.Now, titles[0].Time)
	}
}

func TestCodexSessionEndRepliesFallbackToRolloutModel(t *testing.T) {
	env := fundingEnv(t)
	routeCodex(t, &env)
	path := filepath.Join(os.Getenv("CODEX_HOME"), "sessions", "2026", "09", "19", "rollout-2026-09-19T12-18-12-"+replySession+".jsonl")
	hookruntest.WriteFile(t, filepath.Dir(path), filepath.Base(path), strings.Join([]string{
		`{"type":"session_meta","payload":{"id":"` + replySession + `","cwd":` + strconv.Quote(env.Cwd) + `}}`,
		`{"timestamp":"2026-09-19T18:18:39.000Z","type":"event_msg","payload":{"type":"task_started","turn_id":"` + replyTurn + `","trace_id":"` + replyTrace + `"}}`,
		`{"timestamp":"2026-09-19T18:18:39.100Z","type":"turn_context","payload":{"turn_id":"` + replyTurn + `","cwd":` + strconv.Quote(env.Cwd) + `,"collaboration_mode":{"settings":{"model":"gpt-6-collab"}}}}`,
		`{"timestamp":"2026-09-19T18:18:41.265Z","type":"response_item","payload":{"type":"message","role":"assistant","id":"msg_m1","phase":"commentary","content":[{"type":"output_text","text":"First reply."}]}}`,
		`{"timestamp":"2026-09-19T18:19:00.000Z","type":"event_msg","payload":{"type":"thread_settings_applied","thread_settings":{"cwd":` + strconv.Quote(env.Cwd) + `,"model":"gpt-6.1-pro"}}}`,
		`{"timestamp":"2026-09-19T18:19:47.000Z","type":"response_item","payload":{"type":"message","role":"assistant","id":"msg_m2","phase":"final_answer","content":[{"type":"output_text","text":"Second reply."}]}}`,
		`{"timestamp":"2026-09-19T18:19:48.000Z","type":"event_msg","payload":{"type":"task_complete","turn_id":"` + replyTurn + `"}}`,
	}, "\n")+"\n")

	b, _ := json.Marshal(map[string]any{"session_id": replySession, "cwd": env.Cwd, "transcript_path": path})
	env.Stdin = strings.NewReader(string(b))
	if err := sessionEnd(context.Background(), env); err != nil {
		t.Fatal(err)
	}
	var replies []spool.Event
	for _, e := range hookruntest.Spooled(t, env.Spool) {
		if e.Name == semconv.TermaAssistantMessageEvent {
			replies = append(replies, e)
		}
	}
	if len(replies) != 2 {
		t.Fatalf("expected 2 replies, got %d: %+v", len(replies), replies)
	}
	if got := replies[0].Attrs[semconv.GenAIRequestModelKey]; got != "gpt-6-collab" {
		t.Fatalf("reply[0] model = %v, want %q", got, "gpt-6-collab")
	}
	if got := replies[1].Attrs[semconv.GenAIRequestModelKey]; got != "gpt-6.1-pro" {
		t.Fatalf("reply[1] model = %v, want %q", got, "gpt-6.1-pro")
	}
}

func TestCodexHistoryEmitsTitleAndMatchesScanOnly(t *testing.T) {
	codexDir := t.TempDir()
	t3Dir := t.TempDir()
	t.Setenv("CODEX_HOME", codexDir)
	t.Setenv("T3CODE_HOME", t3Dir)

	sid := "019c0de0-0000-7000-8000-000000000999"
	writeCodexT3StateDB(t, t3Dir, sid, "History T3 Title", "2026-12-01T10:05:00Z")

	path := filepath.Join(codexDir, "sessions", "2026", "12", "01", "rollout-2026-12-01T10-00-00-"+sid+".jsonl")
	writeRollout := func(extraLines ...string) {
		lines := []string{
			`{"timestamp":"2026-12-01T10:00:00Z","type":"session_meta","payload":{"id":"` + sid + `","timestamp":"2026-12-01T10:00:00Z","cwd":"/work/a","originator":"codex_cli_rs","cli_version":"0.159.3"}}`,
			`{"timestamp":"2026-12-01T10:00:01Z","type":"turn_context","payload":{"turn_id":"turn-1","cwd":"/work/a","model":"gpt-6.2-astra"}}`,
			`{"timestamp":"2026-12-01T10:00:02Z","type":"response_item","payload":{"type":"message","role":"assistant","id":"msg_1","content":[{"type":"output_text","text":"done"}]}}`,
		}
		lines = append(lines, extraLines...)
		hookruntest.WriteFile(t, filepath.Dir(path), filepath.Base(path), strings.Join(lines, "\n")+"\n")
	}

	writeRollout()
	hf := agents.HistoryFile{Path: path, SessionID: sid}

	var titles []map[string]string
	err := (Agent{}).ReadHistory(context.Background(), hf, agents.HistoryReadOptions{IncludeSupplemental: true}, func(seg agents.HistorySegment) error {
		if seg.SupplementalLogs == nil {
			return nil
		}
		for _, rl := range seg.SupplementalLogs.ResourceLogs {
			for _, sl := range rl.ScopeLogs {
				for _, lr := range sl.LogRecords {
					if lr.EventName != semconv.TermaSessionTitleEvent {
						continue
					}
					m := map[string]string{}
					for _, kv := range lr.Attributes {
						m[kv.Key] = kv.Value.GetStringValue()
					}
					titles = append(titles, m)
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(titles) != 1 {
		t.Fatalf("expected 1 history title, got %d: %+v", len(titles), titles)
	}
	if titles[0][semconv.TermaSessionTitleKey] != "History T3 Title" || titles[0][semconv.TermaEvidenceSourceKey] != t3state.EvidenceSource {
		t.Fatalf("unexpected history title attrs: %+v", titles[0])
	}

	full := readCodexShapes(t, hf, true, false)
	scan := readCodexShapes(t, hf, true, true)
	if !slices.Equal(full, scan) {
		t.Fatalf("ScanOnly mismatch with title present:\nfull=%+v\nscan=%+v", full, scan)
	}

	writeRollout(
		`{"timestamp":"2026-12-01T10:01:00Z","type":"turn_context","payload":{"turn_id":"turn-2","cwd":"/work/b","model":"gpt-6.2-astra"}}`,
		`{"timestamp":"2026-12-01T10:01:02Z","type":"response_item","payload":{"type":"message","role":"assistant","id":"msg_2","content":[{"type":"output_text","text":"other repo"}]}}`,
	)
	titles = nil
	err = (Agent{}).ReadHistory(context.Background(), hf, agents.HistoryReadOptions{IncludeSupplemental: true}, func(seg agents.HistorySegment) error {
		if seg.SupplementalLogs == nil {
			return nil
		}
		for _, rl := range seg.SupplementalLogs.ResourceLogs {
			for _, sl := range rl.ScopeLogs {
				for _, lr := range sl.LogRecords {
					if lr.EventName == semconv.TermaSessionTitleEvent {
						titles = append(titles, map[string]string{"found": "true"})
					}
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(titles) != 0 {
		t.Fatalf("multi-cwd rollout must withhold history title, got %+v", titles)
	}
	fullMulti := readCodexShapes(t, hf, true, false)
	scanMulti := readCodexShapes(t, hf, true, true)
	if !slices.Equal(fullMulti, scanMulti) {
		t.Fatalf("ScanOnly mismatch for multi-cwd rollout:\nfull=%+v\nscan=%+v", fullMulti, scanMulti)
	}

	hookruntest.WriteFile(t, filepath.Dir(path), filepath.Base(path), strings.Join([]string{
		`{"timestamp":"2026-12-01T10:00:00Z","type":"session_meta","payload":{"id":"` + sid + `","timestamp":"2026-12-01T10:00:00Z","originator":"codex_cli_rs"}}`,
		`{"timestamp":"2026-12-01T10:00:02Z","type":"response_item","payload":{"type":"message","role":"assistant","id":"msg_1","content":[{"type":"output_text","text":"no cwd"}]}}`,
	}, "\n")+"\n")
	titles = nil
	err = (Agent{}).ReadHistory(context.Background(), hf, agents.HistoryReadOptions{IncludeSupplemental: true}, func(seg agents.HistorySegment) error {
		if seg.SupplementalLogs == nil {
			return nil
		}
		for _, rl := range seg.SupplementalLogs.ResourceLogs {
			for _, sl := range rl.ScopeLogs {
				for _, lr := range sl.LogRecords {
					if lr.EventName == semconv.TermaSessionTitleEvent {
						titles = append(titles, map[string]string{"found": "true"})
					}
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(titles) != 0 {
		t.Fatalf("unplaced rollout without cwd must withhold history title, got %+v", titles)
	}
	if !slices.Equal(readCodexShapes(t, hf, true, false), readCodexShapes(t, hf, true, true)) {
		t.Fatalf("ScanOnly mismatch for unplaced rollout")
	}
}

func TestCodexStateDBEdgeCasesAndErrorPropagation(t *testing.T) {
	codexDir := t.TempDir()
	t3Dir := t.TempDir()
	t.Setenv("CODEX_HOME", codexDir)
	t.Setenv("T3CODE_HOME", t3Dir)

	const sid = "019c0de0-0000-7000-8000-000000000777"
	wantMS := time.Date(2026, 12, 10, 8, 30, 0, 123_000_000, time.UTC)
	dbMS, err := sql.Open("sqlite", filepath.Join(codexDir, "state_1.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dbMS.Exec(`CREATE TABLE threads (id TEXT PRIMARY KEY, name TEXT, updated_at_ms INTEGER); INSERT INTO threads VALUES (?, 'MS Title', ?)`, sid, wantMS.UnixMilli()); err != nil {
		t.Fatal(err)
	}
	_ = dbMS.Close()

	got, found, err := readThreadTitle(context.Background(), sid)
	if err != nil || !found || got.Name != "MS Title" || !got.UpdatedAt.Equal(wantMS) {
		t.Fatalf("updated_at_ms = (%+v, %v, %v), want MS Title at %v", got, found, err, wantMS)
	}

	writeCodexStateDB(t, codexDir, "state_2.sqlite", []struct {
		ID        string
		Name      sql.NullString
		Title     string
		UpdatedAt int64
	}{{
		ID:        sid,
		Title:     "Prompt should not be emitted",
		UpdatedAt: time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC).Unix(),
	}})
	got, found, err = readThreadTitle(context.Background(), sid)
	if err != nil || found {
		t.Fatalf("newer DB row with NULL name must stop scanning older DBs and ignore threads.title: got=(%+v, %v, %v)", got, found, err)
	}

	writeCodexStateDB(t, codexDir, "state_2.sqlite", []struct {
		ID        string
		Name      sql.NullString
		Title     string
		UpdatedAt int64
	}{{
		ID:        sid,
		Name:      sql.NullString{String: "Newer Named Title", Valid: true},
		Title:     "Prompt",
		UpdatedAt: time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC).Unix(),
	}})
	dbMinimal, err := sql.Open("sqlite", filepath.Join(codexDir, "state_3.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dbMinimal.Exec(`CREATE TABLE threads (id TEXT PRIMARY KEY)`); err != nil {
		t.Fatal(err)
	}
	_ = dbMinimal.Close()
	got, found, err = readThreadTitle(context.Background(), sid)
	if err != nil || !found || got.Name != "Newer Named Title" {
		t.Fatalf("missing name col should degrade cleanly to older DB: got=(%+v, %v, %v)", got, found, err)
	}

	codexBroken := t.TempDir()
	t3WithTitle := t.TempDir()
	t.Setenv("CODEX_HOME", codexBroken)
	t.Setenv("T3CODE_HOME", t3WithTitle)
	writeCodexT3StateDB(t, t3WithTitle, sid, "T3 Title Should Not Override Error", "2026-12-10T09:00:00Z")
	if err := os.WriteFile(filepath.Join(codexBroken, "state_5.sqlite"), []byte("not a sqlite database"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, found, err := readThreadTitle(context.Background(), sid); err == nil || found {
		t.Fatalf("state DB error must not fall through to T3, got (%+v, %v, %v)", got, found, err)
	}

	codexEmpty := t.TempDir()
	t3Broken := t.TempDir()
	t.Setenv("CODEX_HOME", codexEmpty)
	t.Setenv("T3CODE_HOME", t3Broken)
	if err := os.MkdirAll(filepath.Join(t3Broken, "userdata", "statev2.sqlite"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, found, err := readThreadTitle(context.Background(), sid); err == nil || found {
		t.Fatalf("non-regular T3 DB should propagate t3Err, got (%v, %v)", found, err)
	}
}

func TestCodexPostToolUseTitleThrottleAndCache(t *testing.T) {
	env := fundingEnv(t)
	routeCodex(t, &env)
	codexDir := os.Getenv("CODEX_HOME")
	t3Dir := os.Getenv("T3CODE_HOME")

	now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	env.Now = now
	r, err := env.Repo(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	in := &codexHookInput{SessionID: replySession, Cwd: env.Cwd}

	captureCodexTitleThrottled(context.Background(), env, r, in, true)
	writeCodexT3StateDB(t, t3Dir, replySession, "Arrived During Cooldown", "2026-12-11T10:00:05Z")

	env.Now = now.Add(5 * time.Second)
	captureCodexTitleThrottled(context.Background(), env, r, in, true)
	if titles := hookruntest.Named(hookruntest.Spooled(t, env.Spool), semconv.TermaSessionTitleEvent); len(titles) != 0 {
		t.Fatalf("throttled PostToolUse within cooldown should skip lookup, got %+v", titles)
	}

	captureCodexTitle(context.Background(), env, r, in, true)
	if titles := hookruntest.Named(hookruntest.Spooled(t, env.Spool), semconv.TermaSessionTitleEvent); len(titles) != 1 {
		t.Fatalf("unthrottled Stop/SessionEnd must immediately capture title, got %+v", titles)
	}

	got, found, err := readThreadTitleCached(context.Background(), replySession)
	if err != nil || !found || got.Name != "Arrived During Cooldown" {
		t.Fatalf("readThreadTitleCached(t3) = (%+v, %v, %v)", got, found, err)
	}
	writeCodexStateDB(t, codexDir, "state_5.sqlite", []struct {
		ID        string
		Name      sql.NullString
		Title     string
		UpdatedAt int64
	}{{
		ID:        replySession,
		Name:      sql.NullString{String: "Cached State Name", Valid: true},
		Title:     "Raw",
		UpdatedAt: now.Unix(),
	}})
	got, found, err = readThreadTitleCached(context.Background(), replySession)
	if err != nil || !found || got.Name != "Cached State Name" {
		t.Fatalf("readThreadTitleCached(state) = (%+v, %v, %v)", got, found, err)
	}
}

func TestCodexTimestampTypeDriftTruncationAndErrorThrottle(t *testing.T) {
	codexDir := t.TempDir()
	t3Dir := t.TempDir()
	t.Setenv("CODEX_HOME", codexDir)
	t.Setenv("T3CODE_HOME", t3Dir)

	const (
		sidOld = "019c0de0-0000-7000-8000-000000000801"
		sidNew = "019c0de0-0000-7000-8000-000000000802"
	)
	dbPath := filepath.Join(codexDir, "state_5.sqlite")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE threads (id TEXT PRIMARY KEY, name TEXT, title TEXT, updated_at TEXT, updated_at_ms REAL)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO threads VALUES (?, 'Text Timestamp Name', 'Old', '2026-12-11T00:00:00Z', 1234.5), (?, 'Second Row Name', 'New', '2026-12-12T00:00:00Z', 5678.5)`, sidOld, sidNew); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()

	got, found, err := readThreadTitle(context.Background(), sidOld)
	if err != nil || !found || got.Name != "Text Timestamp Name" || !got.UpdatedAt.IsZero() {
		t.Fatalf("non-integer timestamp drift = (%+v, %v, %v)", got, found, err)
	}

	origMax := codexSnapshotMaxRows
	codexSnapshotMaxRows = 1
	defer func() { codexSnapshotMaxRows = origMax }()

	for _, tc := range []struct{ id, want string }{
		{sidOld, "Text Timestamp Name"},
		{sidNew, "Second Row Name"},
	} {
		got, found, err := readThreadTitleCached(context.Background(), tc.id)
		if err != nil || !found || got.Name != tc.want {
			t.Fatalf("truncated cached state lookup(%s) = (%+v, %v, %v), want %q", tc.id, got, found, err, tc.want)
		}
	}

	titleIndex(t,
		titleLine(sidOld, "Index Old", "2026-12-11T00:00:00Z"),
		titleLine(sidNew, "Index New", "2026-12-12T00:00:00Z"),
	)
	for _, tc := range []struct{ id, want string }{
		{sidOld, "Index Old"},
		{sidNew, "Index New"},
	} {
		got, found, err := readThreadTitleCached(context.Background(), tc.id)
		if err != nil || !found || got.Name != tc.want {
			t.Fatalf("truncated cached index lookup(%s) = (%+v, %v, %v), want %q", tc.id, got, found, err, tc.want)
		}
	}

	env := fundingEnv(t)
	routeCodex(t, &env)
	brokenT3 := os.Getenv("T3CODE_HOME")
	if err := os.MkdirAll(filepath.Join(brokenT3, "userdata", "statev2.sqlite"), 0o700); err != nil {
		t.Fatal(err)
	}
	r, err := env.Repo(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 11, 11, 0, 0, 0, time.UTC)
	env.Now = now
	var stderr strings.Builder
	env.Debug = true
	env.Stderr = &stderr
	in := &codexHookInput{SessionID: replySession, Cwd: env.Cwd}
	captureCodexTitleThrottled(context.Background(), env, r, in, true)
	if got := strings.Count(stderr.String(), "codex title:"); got != 1 {
		t.Fatalf("first broken-DB lookup should log once, got %d (%q)", got, stderr.String())
	}
	env.Now = now.Add(5 * time.Second)
	captureCodexTitleThrottled(context.Background(), env, r, in, true)
	if got := strings.Count(stderr.String(), "codex title:"); got != 1 {
		t.Fatalf("second throttled lookup within cooldown must not re-hit broken DB, got %d (%q)", got, stderr.String())
	}
}
