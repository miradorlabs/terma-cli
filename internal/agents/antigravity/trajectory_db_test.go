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

func TestResolveAntigravityModel(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		base    string
		variant string
		want    string
	}{
		{"t3 display label xhigh", "gemini-4-neon", "Gemini 4 Neon (XHigh)", "gemini-4-neon-xhigh"},
		{"t3 display label high", "gemini-4-neon", "Gemini 4 Neon (High)", "gemini-4-neon-high"},
		{"t3 display label low", "gemini-4-neon", "Gemini 4 Neon (Low)", "gemini-4-neon-low"},
		{"t3 display label medium", "gemini-4-neon", "Gemini 4 Neon (Medium)", "gemini-4-neon-medium"},
		{"t3 display label minimal", "gemini-4-neon", "Gemini 4 Neon (Minimal)", "gemini-4-neon-minimal"},
		{"t3 display label max", "gemini-4-neon", "Gemini 4 Neon (Max)", "gemini-4-neon-max"},
		{"t3 display label non-effort paren", "gemini-4-neon", "Gemini 4 Neon (Preview)", "gemini-4-neon"},
		{"t3 display label multi paren", "gemini-4-neon", "Gemini 4 Neon (High) (Preview)", "gemini-4-neon-high"},
		{"t3 display label no paren", "gemini-4-neon", "Gemini 4 Neon", "gemini-4-neon"},
		{"label only rejected", "", "Gemini 4 Neon (XHigh)", ""},
		{"both labels rejected", "Gemini 4 Neon", "Gemini 4 Neon (High)", ""},
		{"base already has effort", "claude-opus-5-5-medium", "Claude Opus 5.5 (Medium)", "claude-opus-5-5-medium"},
		{"native field 19 with display label", "gemini-3.8-flash-n", "Gemini 3.8 Flash (High)", "gemini-3.8-flash-n-high"},
		{"native field 19 without label", "gemini-3.8-flash-n", "", "gemini-3.8-flash-n"},
		{"slug variant extends base", "gemini-4-neon", "gemini-4-neon-xhigh", "gemini-4-neon-xhigh"},
		{"slug variant without base", "", "gemini-4-neon-xhigh", "gemini-4-neon-xhigh"},
		{"unrelated slug variant keeps base", "gemini-4-neon", "auto", "gemini-4-neon"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := resolveAntigravityModel(tc.base, tc.variant); got != tc.want {
				t.Fatalf("resolveAntigravityModel(%q, %q) = %q, want %q", tc.base, tc.variant, got, tc.want)
			}
		})
	}
}

func TestReadAntigravityTrajectoryModels(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "conv.db")
	writeTrajectoryDB(t, dbPath, [][]byte{
		encodeGenMeta([]int64{1, 2}, "gemini-4-neon", "Gemini 4 Neon (High)"),
		encodeGenMeta([]int64{3, 4}, "gemini-4-neon", ""),
		encodeGenMeta([]int64{5}, "gemini-4-neon", "Gemini 4 Neon (XHigh)"),
		encodeGenMeta([]int64{6}, "", "Gemini 4 Neon (Low)"),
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
	if got := models.exactForStep(6); got != "" {
		t.Errorf("label-only row step 6 = %q, want empty", got)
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
		encodeGenMeta([]int64{1, 2}, "gemini-4-neon", "Gemini 4 Neon (High)"),
		encodeGenMeta([]int64{3}, "gemini-4-neon", "Gemini 4 Neon (High)"),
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
		encodeGenMeta([]int64{1}, "gemini-4-neon", "Gemini 4 Neon (XHigh)"),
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

func TestTrajectoryDBEdgeCasesAndIncrementalSync(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()

	var unpacked []byte
	var inner []byte
	inner = protowire.AppendTag(inner, genMetaBaseModelField, protowire.BytesType)
	inner = protowire.AppendString(inner, "unpacked-model")
	unpacked = protowire.AppendTag(unpacked, genMetaStepIndicesField, protowire.VarintType)
	unpacked = protowire.AppendVarint(unpacked, 7)
	unpacked = protowire.AppendTag(unpacked, genMetaStepIndicesField, protowire.VarintType)
	unpacked = protowire.AppendVarint(unpacked, 8)
	unpacked = protowire.AppendTag(unpacked, genMetaStepIndicesField, protowire.VarintType)
	unpacked = protowire.AppendVarint(unpacked, ^uint64(0))
	unpacked = protowire.AppendTag(unpacked, genMetaModelInfoField, protowire.BytesType)
	unpacked = protowire.AppendBytes(unpacked, inner)

	corrupt := append(encodeGenMeta([]int64{9}, "partial-ok", ""), 0xff, 0xff)

	dbPath := filepath.Join(dir, "edges.db")
	writeTrajectoryDB(t, dbPath, [][]byte{
		encodeGenMeta([]int64{1}, "model-stepped", ""),
		encodeGenMeta(nil, "aux-stepless", ""),
		unpacked,
		corrupt,
	})
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO gen_metadata (idx, data, size) VALUES (4, zeroblob(?), ?)`, antigravityGenMetaMaxBytes+1, antigravityGenMetaMaxBytes+1); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()

	models, err := readAntigravityTrajectoryModels(context.Background(), dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := models.exactForStep(1); got != "model-stepped" {
		t.Errorf("exactForStep(1) = %q, want model-stepped", got)
	}
	if got := models.exactForStep(7); got != "unpacked-model" {
		t.Errorf("exactForStep(7) = %q, want unpacked-model", got)
	}
	if got := models.exactForStep(8); got != "unpacked-model" {
		t.Errorf("exactForStep(8) = %q, want unpacked-model", got)
	}
	for step := range models.byStep {
		if step < 0 {
			t.Errorf("overflow varint must not produce negative step index %d", step)
		}
	}
	if got := models.exactForStep(9); got != "partial-ok" {
		t.Errorf("exactForStep(9) = %q, want partial-ok", got)
	}
	if got := models.exactForStep(42); got != "" {
		t.Errorf("exactForStep(42) = %q, want empty", got)
	}
	if got := models.latest; got != "partial-ok" {
		t.Errorf("latest = %q, want partial-ok (stepless aux must not override stepped)", got)
	}

	latest, err := readAntigravityLatestModel(context.Background(), dbPath)
	if err != nil || latest != "partial-ok" {
		t.Fatalf("readAntigravityLatestModel = (%q, %v), want partial-ok", latest, err)
	}

	steplessDB := filepath.Join(dir, "stepless.db")
	writeTrajectoryDB(t, steplessDB, [][]byte{encodeGenMeta(nil, "only-stepless", "")})
	latest, err = readAntigravityLatestModel(context.Background(), steplessDB)
	if err != nil || latest != "only-stepless" {
		t.Fatalf("stepless latest = (%q, %v), want only-stepless", latest, err)
	}

	driftDB := filepath.Join(dir, "drift.db")
	ddb, err := sql.Open("sqlite", driftDB)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ddb.Exec(`CREATE TABLE gen_metadata (id INTEGER PRIMARY KEY)`); err != nil {
		t.Fatal(err)
	}
	_ = ddb.Close()
	if got, err := readAntigravityTrajectoryModels(context.Background(), driftDB); err != nil || got.latest != "" {
		t.Fatalf("schema drift = (%+v, %v), want empty nil", got, err)
	}

	incDB := filepath.Join(dir, "inc.db")
	writeTrajectoryDB(t, incDB, [][]byte{
		encodeGenMeta([]int64{1}, "model-a", ""),
		encodeGenMeta(nil, "aux-ignore", ""),
	})
	var state antigravityCallState
	if err := updateAntigravityTrajectoryModels(context.Background(), incDB, &state); err != nil {
		t.Fatal(err)
	}
	if state.GenMetaNextIdx != 2 || state.GenMetaFileKey == nil || state.Model != "model-a" || state.StepModels[1] != "model-a" {
		t.Fatalf("after first sync: %+v", state)
	}
	if err := updateAntigravityTrajectoryModels(context.Background(), incDB, &state); err != nil {
		t.Fatal(err)
	}
	db2, err := sql.Open("sqlite", incDB)
	if err != nil {
		t.Fatal(err)
	}
	blobB := encodeGenMeta([]int64{3}, "model-b", "")
	if _, err := db2.Exec(`INSERT INTO gen_metadata (idx, data, size) VALUES (2, ?, ?)`, blobB, len(blobB)); err != nil {
		t.Fatal(err)
	}
	_ = db2.Close()
	future := time.Now().Add(2 * time.Second)
	_ = os.Chtimes(incDB, future, future)
	if err := updateAntigravityTrajectoryModels(context.Background(), incDB, &state); err != nil {
		t.Fatal(err)
	}
	if state.GenMetaNextIdx != 3 || state.Model != "model-b" || state.StepModels[3] != "model-b" {
		t.Fatalf("after incremental sync: %+v", state)
	}
}

func TestAntigravityACPMidSessionModelSwitchUpdatesPendingPre(t *testing.T) {
	root := hookruntest.InitRepo(t)
	home := isolatedHome(t)
	t3Root := filepath.Join(home, ".t3")
	provider := filepath.Join(t3Root, "userdata", "providers", "antigravity", filepath.Base(t3Provider))
	appData := filepath.Join(provider, t3AppDataDir)
	const id = "955d6410-fdcf-4b3f-a4ae-e867d6b3b3b9"
	dbPath := filepath.Join(appData, "conversations", id+".db")
	transcript := filepath.Join(appData, "brain", id, ".system_generated", "logs", antigravityTranscriptName)
	if err := os.MkdirAll(filepath.Dir(transcript), 0o700); err != nil {
		t.Fatal(err)
	}
	writeTrajectoryDB(t, dbPath, [][]byte{
		encodeGenMeta([]int64{1}, "model-a", ""),
	})

	policy := hookruntest.Admitting(root)
	policy.Mode = "global"
	policy.IncludePrompts = true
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
	t1Prompt := `{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-12-11T10:00:00Z","content":"turn one"}`
	t1Call := `{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-11T10:00:01Z","input_tokens":50,"output_tokens":10,"content":"reply one"}`
	writeLines(t1Prompt, t1Call)
	run(postInvocation, map[string]any{"invocationNum": 1, "initialNumSteps": 0})

	run(preInvocation, map[string]any{"invocationNum": 2, "initialNumSteps": 2})
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	blobB := encodeGenMeta([]int64{3}, "model-b", "")
	if _, err := db.Exec(`INSERT INTO gen_metadata (idx, data, size) VALUES (1, ?, ?)`, blobB, len(blobB)); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	future := time.Now().Add(2 * time.Second)
	_ = os.Chtimes(dbPath, future, future)
	t2Prompt := `{"step_index":2,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-12-11T10:01:00Z","content":"turn two"}`
	t2Call := `{"step_index":3,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-11T10:01:01Z","input_tokens":60,"output_tokens":12,"content":"reply two"}`
	writeLines(t1Prompt, t1Call, t2Prompt, t2Call)
	run(postInvocation, map[string]any{"invocationNum": 2, "initialNumSteps": 2})

	spooled := hookruntest.Spooled(t, sp)
	var preTurn2Model string
	for _, ev := range hookruntest.Named(spooled, semconv.TermaSessionObservationEvent) {
		if ev.Attrs[semconv.TermaHookEventKey] == "PreInvocation" && ev.Attrs[semconv.TermaTurnIDKey] == "turn-3" {
			preTurn2Model, _ = ev.Attrs[semconv.GenAIRequestModelKey].(string)
		}
	}
	if preTurn2Model != "model-b" {
		t.Fatalf("turn-3 PreInvocation model = %q, want model-b", preTurn2Model)
	}
	calls := hookruntest.Named(spooled, semconv.TermaModelCallEvent)
	if len(calls) != 2 || calls[0].Attrs[semconv.GenAIRequestModelKey] != "model-a" || calls[1].Attrs[semconv.GenAIRequestModelKey] != "model-b" {
		t.Fatalf("model_call models = %+v, want [model-a, model-b]", calls)
	}
}

func TestAntigravityHistoryModelPrefersPriorTurnOverFutureLatest(t *testing.T) {
	g := newHistoryRig(t)
	repo := hookruntest.InitRepo(t)
	appData := g.t3AppData("antigravity", "abc")
	const id = "955d6410-fdcf-4b3f-a4ae-e867d6b3b3b2"
	writeTrajectoryDB(t, antigravityTrajectoryDBPath(appData, id), [][]byte{
		encodeGenMeta([]int64{1}, "model-turn-1", ""),
		encodeGenMeta([]int64{5}, "model-turn-2", ""),
	})
	g.summaryIn(appData, id, antigravitySummary{workspaces: []antigravityWorkspace{repoWorkspace(repo)}})
	g.conversationIn(appData, id,
		`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-12-11T10:00:00Z","content":"t1"}`,
		`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-11T10:00:01Z","input_tokens":10,"output_tokens":5,"content":"r1"}`,
		`{"step_index":2,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-11T10:00:02Z","input_tokens":10,"output_tokens":5,"content":"r2"}`,
		`{"step_index":4,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-12-11T10:01:00Z","content":"t2"}`,
		`{"step_index":5,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-12-11T10:01:01Z","input_tokens":10,"output_tokens":5,"content":"r3"}`,
	)

	records, _ := g.read(id, agents.HistoryReadOptions{IncludeSupplemental: true, AdmitPath: agyAdmit(repo)})
	var callModels []string
	for _, r := range records {
		if r.name != semconv.TermaModelCallEvent {
			continue
		}
		for _, kv := range r.attrs {
			if kv.GetKey() == semconv.GenAIRequestModelKey {
				callModels = append(callModels, kv.GetValue().GetStringValue())
			}
		}
	}
	if len(callModels) != 3 || callModels[0] != "model-turn-1" || callModels[1] != "model-turn-1" || callModels[2] != "model-turn-2" {
		t.Fatalf("callModels = %v, want [model-turn-1 model-turn-1 model-turn-2]", callModels)
	}
}
