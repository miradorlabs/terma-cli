package antigravity

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protowire"
	_ "modernc.org/sqlite"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/internal/t3state"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/session"
)

func encodeGenMeta(steps []int64, baseModel, variantModel string) []byte {
	var inner []byte
	if baseModel != "" {
		inner = protowire.AppendTag(inner, 19, protowire.BytesType)
		inner = protowire.AppendString(inner, baseModel)
	}
	if variantModel != "" {
		inner = protowire.AppendTag(inner, 21, protowire.BytesType)
		inner = protowire.AppendString(inner, variantModel)
	}
	var packed []byte
	for _, s := range steps {
		packed = protowire.AppendVarint(packed, uint64(s))
	}
	var outer []byte
	if len(packed) > 0 {
		outer = protowire.AppendTag(outer, 2, protowire.BytesType)
		outer = protowire.AppendBytes(outer, packed)
	}
	if len(inner) > 0 {
		outer = protowire.AppendTag(outer, 1, protowire.BytesType)
		outer = protowire.AppendBytes(outer, inner)
	}
	return outer
}

func writeTrajectoryDB(t *testing.T, path string, rows [][]byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec(`CREATE TABLE gen_metadata (idx INTEGER PRIMARY KEY, data BLOB, size INTEGER NOT NULL DEFAULT 0)`); err != nil {
		t.Fatal(err)
	}
	for i, blob := range rows {
		if _, err := db.Exec(`INSERT INTO gen_metadata (idx, data, size) VALUES (?, ?, ?)`, i, blob, len(blob)); err != nil {
			t.Fatal(err)
		}
	}
}

func writeT3StateTitle(t *testing.T, dbPath, threadID, nativeID, title, updatedAt string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	schema := `
	CREATE TABLE IF NOT EXISTS orchestration_v2_projection_provider_threads (
		provider_thread_id TEXT PRIMARY KEY,
		thread_id TEXT,
		updated_at TEXT NOT NULL,
		payload_json TEXT NOT NULL
	);
	CREATE TABLE IF NOT EXISTS orchestration_v2_projection_threads (
		thread_id TEXT PRIMARY KEY,
		title TEXT NOT NULL,
		updated_at TEXT NOT NULL,
		deleted_at TEXT
	);`
	if _, err := db.Exec(schema); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT OR REPLACE INTO orchestration_v2_projection_threads (thread_id, title, updated_at, deleted_at) VALUES (?, ?, ?, NULL)`, threadID, title, updatedAt); err != nil {
		t.Fatal(err)
	}
	payload, _ := json.Marshal(map[string]any{"nativeThreadRef": map[string]any{"nativeId": nativeID}})
	if _, err := db.Exec(`INSERT OR REPLACE INTO orchestration_v2_projection_provider_threads (provider_thread_id, thread_id, updated_at, payload_json) VALUES (?, ?, ?, ?)`, "pt-"+threadID, threadID, updatedAt, string(payload)); err != nil {
		t.Fatal(err)
	}
}

func TestReadAntigravityTrajectoryModels(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "conv.db")
	writeTrajectoryDB(t, dbPath, [][]byte{
		encodeGenMeta([]int64{1, 2}, "gemini-4-neon", "gemini-4-neon-high"),
		encodeGenMeta([]int64{3, 4}, "gemini-4-neon", ""),
		encodeGenMeta([]int64{5}, "", "gemini-4-neon-xhigh"),
	})

	models, err := readAntigravityTrajectoryModels(context.Background(), dbPath)
	if err != nil {
		t.Fatal(err)
	}
	for step, want := range map[int64]string{
		1:  "gemini-4-neon-high",
		2:  "gemini-4-neon-high",
		3:  "gemini-4-neon",
		5:  "gemini-4-neon-xhigh",
		99: "gemini-4-neon-xhigh",
		-1: "gemini-4-neon-xhigh",
	} {
		if got := models.forStep(step); got != want {
			t.Errorf("forStep(%d) = %q, want %q", step, got, want)
		}
	}

	emptyPath := filepath.Join(dir, "empty.db")
	if err := os.WriteFile(emptyPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	emptyModels, err := readAntigravityTrajectoryModels(context.Background(), emptyPath)
	if err != nil || emptyModels.forStep(1) != "" {
		t.Fatalf("empty db = (%+v, %v), want empty without error", emptyModels, err)
	}
}

func TestAntigravityACPLiveModelFromTrajectoryDBAndTitleFromT3(t *testing.T) {
	root := hookruntest.InitRepo(t)
	home := isolatedHome(t)
	t3Root := filepath.Join(home, ".t3")
	provider := filepath.Join(t3Root, "userdata", "providers", "antigravity", filepath.Base(t3Provider))
	appData := filepath.Join(provider, t3AppDataDir)
	t3DB := filepath.Join(t3Root, "userdata", "statev2.sqlite")
	const id = "955d6410-fdcf-4b3f-a4ae-e867d6b3b3b0"
	dbPath := filepath.Join(appData, "conversations", id+".db")
	transcript := filepath.Join(appData, "brain", id, ".system_generated", "logs", antigravityTranscriptName)
	if err := os.MkdirAll(filepath.Dir(transcript), 0o700); err != nil {
		t.Fatal(err)
	}
	writeTrajectoryDB(t, dbPath, [][]byte{
		encodeGenMeta([]int64{1, 2}, "gemini-4-neon", "gemini-4-neon-high"),
		encodeGenMeta([]int64{3}, "gemini-4-neon", "gemini-4-neon-high"),
	})
	writeT3StateTitle(t, t3DB, "thread-1", id, "Fix Session Metadata", "2026-12-11T10:00:02Z")

	edited := filepath.Join(root, "fix.go")
	hookruntest.WriteFile(t, root, "fix.go", "package main\n")

	policy := hookruntest.Admitting(root)
	policy.Mode = "global"
	policy.IncludePrompts = true
	policy.IncludeToolContent = true
	sp, _ := hookruntest.OpenSpool(t.TempDir())
	stateDir := t.TempDir()
	run := func(h func(context.Context, hookrun.Env) error, body map[string]any) {
		t.Helper()
		body["conversationId"] = id
		body["workspacePaths"] = []string{root}
		body["transcriptPath"] = dbPath
		b, _ := json.Marshal(body)
		var stdout bytes.Buffer
		env := hookrun.Env{
			StateDir: stateDir, Now: time.Now(), Cwd: filepath.Join(provider, "config"),
			Policy: policy, Agents: []string{Agent{}.Name()},
			Stdin: bytes.NewReader(b), Stdout: &stdout, Spool: sp, Version: "test",
		}
		if err := h(context.Background(), env); err != nil {
			t.Fatal(err)
		}
	}
	writeLines := func(lines ...string) {
		t.Helper()
		if err := os.WriteFile(transcript, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	run(preInvocation, map[string]any{"invocationNum": 1, "initialNumSteps": 0})
	t1Prompt := `{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-12-11T10:00:00Z","content":"fix metadata"}`
	t1Call1 := `{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-11T10:00:01Z","input_tokens":100,"cache_read_tokens":20,"output_tokens":15,"tool_calls":[{"name":"write_to_file","args":{"TargetFile":"` + hookruntest.InJSON(edited) + `","CodeContent":"package main\n"}}]}`
	t1Done := `{"step_index":2,"source":"SYSTEM","type":"CODE_ACTION","status":"DONE","created_at":"2026-12-11T10:00:01Z"}`
	t1Call2 := `{"step_index":3,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-11T10:00:02Z","input_tokens":200,"cache_read_tokens":30,"output_tokens":25,"content":"done fixing"}`
	writeLines(t1Prompt, t1Call1, t1Done, t1Call2)
	run(postInvocation, map[string]any{"invocationNum": 1, "initialNumSteps": 0})

	writeT3StateTitle(t, t3DB, "thread-1", id, "Fix Codex and Antigravity Metadata", "2026-12-11T10:01:00Z")
	run(stop, map[string]any{"executionNum": 0, "fullyIdle": true, "terminationReason": "SESSION_END"})

	spooled := hookruntest.Spooled(t, sp)
	for _, kind := range []string{semconv.TermaModelCallEvent, semconv.TermaAssistantMessageEvent, semconv.TermaToolCallEvent, semconv.TermaSessionObservationEvent} {
		evs := hookruntest.Named(spooled, kind)
		if len(evs) == 0 {
			t.Fatalf("no %s events spooled", kind)
		}
		for _, e := range evs {
			if got := e.Attrs[semconv.GenAIRequestModelKey]; got != "gemini-4-neon-high" {
				t.Errorf("%s model = %v, want gemini-4-neon-high (attrs=%+v)", kind, got, e.Attrs)
			}
		}
	}
	store := session.Open(filepath.Join(root, ".git", "terma"))
	active, ok := store.Active(time.Now(), 0)
	if !ok || active == nil || active.Model != "gemini-4-neon-high" {
		t.Fatalf("active session = %+v (ok=%v), want model gemini-4-neon-high", active, ok)
	}

	titles := hookruntest.Named(spooled, semconv.TermaSessionTitleEvent)
	if len(titles) != 2 {
		t.Fatalf("titles = %d, want 2 (initial + rename): %+v", len(titles), titles)
	}
	if titles[0].Attrs[semconv.TermaSessionTitleKey] != "Fix Session Metadata" || titles[0].Attrs[semconv.TermaEvidenceSourceKey] != t3state.EvidenceSource {
		t.Errorf("title[0] = %+v", titles[0].Attrs)
	}
	if titles[1].Attrs[semconv.TermaSessionTitleKey] != "Fix Codex and Antigravity Metadata" || titles[1].Attrs[semconv.TermaEvidenceSourceKey] != t3state.EvidenceSource {
		t.Errorf("title[1] = %+v", titles[1].Attrs)
	}
}

func TestAntigravityHistoryModelFromTrajectoryDBAndTitleFromT3(t *testing.T) {
	g := newHistoryRig(t)
	repo := hookruntest.InitRepo(t)
	appData := g.t3AppData("antigravity", "abc")
	t3DB := t3state.DBPathFromProviderPath(appData)
	const id = "955d6410-fdcf-4b3f-a4ae-e867d6b3b3b1"
	writeTrajectoryDB(t, antigravityTrajectoryDBPath(appData, id), [][]byte{
		encodeGenMeta([]int64{1}, "gemini-4-neon", "gemini-4-neon-xhigh"),
	})
	writeT3StateTitle(t, t3DB, "thread-hist", id, "History T3 Title", "2026-12-11T10:00:02Z")
	g.summaryIn(appData, id, antigravitySummary{workspaces: []antigravityWorkspace{repoWorkspace(repo)}})
	g.conversationIn(appData, id,
		`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-12-11T10:00:00Z","content":"hello"}`,
		`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-11T10:00:01Z","input_tokens":50,"output_tokens":10,"content":"hi there"}`,
	)

	records, _ := g.read(id, agents.HistoryReadOptions{IncludeSupplemental: true, AdmitPath: agyAdmit(repo)})
	attrStr := func(r historyRecord, key string) string {
		for _, kv := range r.attrs {
			if kv.GetKey() == key {
				return kv.GetValue().GetStringValue()
			}
		}
		return ""
	}
	var sawStart, sawCall, sawReply, sawTitle bool
	for _, r := range records {
		switch r.name {
		case semconv.TermaSessionStartEvent:
			sawStart = true
			if got := attrStr(r, semconv.GenAIRequestModelKey); got != "gemini-4-neon-xhigh" {
				t.Errorf("session.start model = %q, want gemini-4-neon-xhigh", got)
			}
		case semconv.TermaModelCallEvent:
			sawCall = true
			if got := attrStr(r, semconv.GenAIRequestModelKey); got != "gemini-4-neon-xhigh" {
				t.Errorf("model_call model = %q, want gemini-4-neon-xhigh", got)
			}
		case semconv.TermaAssistantMessageEvent:
			sawReply = true
			if got := attrStr(r, semconv.GenAIRequestModelKey); got != "gemini-4-neon-xhigh" {
				t.Errorf("assistant.message model = %q, want gemini-4-neon-xhigh", got)
			}
		case semconv.TermaSessionTitleEvent:
			sawTitle = true
			if got := attrStr(r, semconv.TermaSessionTitleKey); got != "History T3 Title" {
				t.Errorf("title = %q, want History T3 Title", got)
			}
			if got := attrStr(r, semconv.TermaEvidenceSourceKey); got != t3state.EvidenceSource {
				t.Errorf("title source = %q, want %q", got, t3state.EvidenceSource)
			}
		}
	}
	if !sawStart || !sawCall || !sawReply || !sawTitle {
		t.Fatalf("missing events: start=%v call=%v reply=%v title=%v", sawStart, sawCall, sawReply, sawTitle)
	}
}
