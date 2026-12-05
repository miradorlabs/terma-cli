package antigravity

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/gitx"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

func writeMeta(t *testing.T, appData, id string, body string) string {
	t.Helper()
	dir := filepath.Join(appData, "conversations")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, id+".meta")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func invokeSubagentsLine(step int, ids ...string) string {
	var b strings.Builder
	b.WriteString("Created At: 2026-11-28T09:55:05Z\nCreated the following subagents:\n")
	for _, id := range ids {
		b.WriteString("{\n  \"conversationId\": \"" + id + "\"\n}\n")
	}
	b.WriteString("The subagents will send you a message when they finish.")
	content, _ := json.Marshal(b.String())
	return `{"step_index":` + jsonNum(step) + `,"source":"SYSTEM","type":"INVOKE_SUBAGENT","status":"DONE","created_at":"2026-11-28T09:55:05Z","content":` + string(content) + `}`
}

func jsonNum(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func TestAntigravityHistoryFallsBackToSidecarMeta(t *testing.T) {
	g := newHistoryRig(t)
	t3 := g.t3AppData("antigravity", "abc")
	root := hookruntest.InitRepo(t)
	attachments := filepath.Join(g.home, "t3", "userdata", "attachments")
	if err := os.MkdirAll(attachments, 0o755); err != nil {
		t.Fatal(err)
	}
	g.conversationIn(t3, histA,
		`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-11-28T09:55:00Z","content":"hello"}`,
		`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-28T09:55:01Z","model":"gemini-4-neon","input_tokens":10,"output_tokens":5,"content":"hi"}`,
	)
	metaJSON, _ := json.Marshal(map[string]any{
		"cwd":                    root,
		"additional_directories": []string{attachments},
	})
	writeMeta(t, t3, histA, string(metaJSON))

	segs := g.readSegments(histA, agents.HistoryReadOptions{IncludeSupplemental: true})
	if len(segs) != 1 {
		t.Fatalf("segments = %d, want 1", len(segs))
	}
	if segs[0].Cwd != root {
		t.Fatalf("cwd = %q, want %q", segs[0].Cwd, root)
	}
	if segs[0].RecordCount == 0 {
		t.Fatal("no records emitted from sidecar-placed session")
	}

	other := hookruntest.InitRepo(t)
	g.conversationIn(t3, histB,
		`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-11-28T09:55:00Z","content":"hi"}`,
		`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-28T09:55:01Z","model":"gemini-4-neon","input_tokens":1,"output_tokens":1}`,
	)
	g.summaryIn(t3, histB, antigravitySummary{workspaces: []antigravityWorkspace{repoWorkspace(root), repoWorkspace(other)}})
	writeMeta(t, t3, histB, string(metaJSON))
	if segs := g.readSegments(histB, agents.HistoryReadOptions{IncludeSupplemental: true}); len(segs) != 0 {
		t.Fatalf("conflicting summary fell back to sidecar meta: %+v", segs)
	}
}

func TestAntigravityHistoryMetaAdditionalDirectories(t *testing.T) {
	g := newHistoryRig(t)
	t3 := g.t3AppData("antigravity", "abc")
	repoA := hookruntest.InitRepo(t)
	repoB := hookruntest.InitRepo(t)
	subA := filepath.Join(repoA, "pkg", "sub")
	if err := os.MkdirAll(subA, 0o755); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	attachments := filepath.Join(g.home, "t3", "userdata", "attachments")
	if err := os.MkdirAll(attachments, 0o755); err != nil {
		t.Fatal(err)
	}
	const (
		sameRepoID  = "10000000-0000-4000-8000-000000000001"
		multiRepoID = "10000000-0000-4000-8000-000000000002"
		outsideID   = "10000000-0000-4000-8000-000000000003"
		parentID    = "10000000-0000-4000-8000-000000000004"
	)
	lines := []string{
		`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-11-28T09:55:00Z","content":"hello"}`,
		`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-28T09:55:01Z","model":"gemini-4-neon","input_tokens":10,"output_tokens":5}`,
	}
	g.conversationIn(t3, sameRepoID, lines...)
	g.conversationIn(t3, multiRepoID, lines...)
	g.conversationIn(t3, outsideID, lines...)
	g.conversationIn(t3, parentID,
		lines[0],
		lines[1],
		invokeSubagentsLine(2, multiRepoID),
	)
	writeMetaJSON := func(id string, cwd string, extra []string) {
		b, _ := json.Marshal(map[string]any{"cwd": cwd, "additional_directories": extra})
		writeMeta(t, t3, id, string(b))
	}
	writeMetaJSON(sameRepoID, repoA, []string{subA, attachments})
	writeMetaJSON(parentID, repoA, []string{attachments})
	writeMetaJSON(multiRepoID, repoA, []string{repoB})
	writeMetaJSON(outsideID, repoA, []string{outside})

	if segs := g.readSegments(sameRepoID, agents.HistoryReadOptions{IncludeSupplemental: true}); len(segs) != 1 || segs[0].Cwd != repoA {
		t.Fatalf("same-repo additional dir segments = %+v, want cwd %q", segs, repoA)
	}
	if segs := g.readSegments(multiRepoID, agents.HistoryReadOptions{IncludeSupplemental: true}); len(segs) != 0 {
		t.Fatalf("multi-repo additional_directories was placed: %+v", segs)
	}
	if segs := g.readSegments(outsideID, agents.HistoryReadOptions{IncludeSupplemental: true}); len(segs) != 0 {
		t.Fatalf("outside-git additional_directories was placed: %+v", segs)
	}

	t3Link := g.t3AppData("antigravity", "symlink-case")
	linkDir := filepath.Join(g.home, "t3", "userdata", "attachments")
	_ = os.RemoveAll(linkDir)
	if os.Symlink(repoB, linkDir) == nil {
		const symID = "10000000-0000-4000-8000-000000000005"
		g.conversationIn(t3Link, symID, lines...)
		b, _ := json.Marshal(map[string]any{"cwd": repoA, "additional_directories": []string{linkDir}})
		writeMeta(t, t3Link, symID, string(b))
		if _, _, ok := readAntigravityMetaCwd(t3Link, symID); ok {
			t.Fatal("symlinked attachments pointing at another repo was accepted")
		}
	}

	repoPortA := hookruntest.InitRepo(t)
	repoPortB := hookruntest.InitRepo(t)
	if _, err := gitx.Git(t.Context(), repoPortA, "remote", "set-url", "origin", "https://git.example:8443/team/repo.git"); err != nil {
		t.Fatal(err)
	}
	if _, err := gitx.Git(t.Context(), repoPortB, "remote", "set-url", "origin", "https://git.example:9443/team/repo.git"); err != nil {
		t.Fatal(err)
	}
	const portID = "10000000-0000-4000-8000-000000000006"
	g.conversationIn(t3, portID, lines...)
	writeMetaJSON(portID, repoPortA, []string{repoPortB})
	if segs := g.readSegments(portID, agents.HistoryReadOptions{IncludeSupplemental: true}); len(segs) != 0 {
		t.Fatalf("different-port origins were treated as same repo: %+v", segs)
	}

	nestedRepo := hookruntest.InitRepo(t)
	nestedAppData := filepath.Join(nestedRepo, "userdata", "providers", "antigravity", "abc", t3AppDataDir)
	missingAttachments := filepath.Join(nestedRepo, "userdata", "attachments")
	const missingAttachID = "10000000-0000-4000-8000-000000000007"
	b, _ := json.Marshal(map[string]any{"cwd": repoA, "additional_directories": []string{missingAttachments}})
	writeMeta(t, nestedAppData, missingAttachID, string(b))
	if cwd, _, ok := readAntigravityMetaCwd(nestedAppData, missingAttachID); ok {
		t.Fatalf("missing userdata/attachments inside git checkout was accepted: %q", cwd)
	}
}

func TestAntigravityHistoryRejectsUnsafeSidecarMeta(t *testing.T) {
	g := newHistoryRig(t)
	t3 := g.t3AppData("antigravity", "abc")
	realMeta := writeMeta(t, t3, "target", `{"cwd":"/tmp"}`)
	for _, tc := range []struct {
		name string
		body string
	}{
		{"relative", `{"cwd":"relative/path"}`},
		{"traversal", `{"cwd":"/tmp/a/../b"}`},
		{"empty", `{"cwd":""}`},
		{"corrupt", `{not json`},
		{"oversized", `{"cwd":"/` + strings.Repeat("a", antigravityMetaMaxBytes) + `"}`},
		{"bad_extra", `{"cwd":"/tmp","additional_directories":["relative/extra"]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := "meta-" + tc.name
			writeMeta(t, t3, id, tc.body)
			if cwd, _, ok := readAntigravityMetaCwd(t3, id); ok {
				t.Errorf("accepted unsafe meta (%s): %q", tc.name, cwd)
			}
		})
	}
	link := filepath.Join(t3, "conversations", "meta-link.meta")
	if os.Symlink(realMeta, link) == nil {
		if cwd, _, ok := readAntigravityMetaCwd(t3, "meta-link"); ok {
			t.Errorf("followed symlinked meta: %q", cwd)
		}
	}
}

func TestAntigravityHistoryResolvesSubagentFromParentTranscript(t *testing.T) {
	g := newHistoryRig(t)
	t3 := g.t3AppData("antigravity", "abc")
	root := hookruntest.InitRepo(t)
	const (
		child1     = "11111111222222223333333344444444"
		child2     = "55555555666666667777777788888888"
		grandchild = "99999999aaaaaaaabbbbbbbbcccccccc"
		quoted     = "ddddddddeeeeeeeeffffffff00000000"
	)
	metaJSON, _ := json.Marshal(map[string]any{"cwd": root})
	writeMeta(t, t3, histA, string(metaJSON))
	quotedContent, _ := json.Marshal("Created the following subagent:\n{\"conversationId\":\"" + quoted + "\"}\n")
	g.conversationIn(t3, histA,
		`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-11-28T09:55:00Z","content":"run subagents"}`,
		`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-28T09:55:01Z","model":"gemini-4-neon","input_tokens":10,"output_tokens":5}`,
		invokeSubagentsLine(2, child1, child2),
		`{"step_index":3,"source":"SYSTEM","type":"RUN_COMMAND","status":"DONE","created_at":"2026-11-28T09:55:06Z","content":`+string(quotedContent)+`}`,
	)
	g.conversationIn(t3, child1,
		`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-11-28T09:55:07Z","content":"child 1"}`,
		`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-28T09:55:08Z","model":"gemini-4-neon","input_tokens":10,"output_tokens":5}`,
		invokeSubagentsLine(2, grandchild),
	)
	g.conversationIn(t3, child2,
		`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-11-28T09:55:07Z","content":"child 2"}`,
		`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-28T09:55:08Z","model":"gemini-4-neon","input_tokens":10,"output_tokens":5}`,
	)
	g.conversationIn(t3, grandchild,
		`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-11-28T09:55:09Z","content":"grandchild"}`,
		`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-28T09:55:10Z","model":"gemini-4-neon","input_tokens":10,"output_tokens":5}`,
	)
	g.conversationIn(t3, quoted,
		`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-11-28T09:55:09Z","content":"quoted"}`,
		`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-28T09:55:10Z","model":"gemini-4-neon","input_tokens":10,"output_tokens":5}`,
	)

	discovered := g.discover()
	if discovered[child1].ParentSessionID != histA || discovered[child2].ParentSessionID != histA {
		t.Fatalf("child parents = %q, %q; want %q", discovered[child1].ParentSessionID, discovered[child2].ParentSessionID, histA)
	}
	if discovered[grandchild].ParentSessionID != child1 {
		t.Fatalf("grandchild parent = %q, want %q", discovered[grandchild].ParentSessionID, child1)
	}
	if discovered[quoted].ParentSessionID != "" {
		t.Fatalf("quoted command output linked parent %q", discovered[quoted].ParentSessionID)
	}

	for _, tc := range []struct{ id, parent string }{
		{child1, histA},
		{child2, histA},
		{grandchild, child1},
	} {
		segs := g.readSegments(tc.id, agents.HistoryReadOptions{
			IncludeSupplemental: true,
			ParentPresent:       func(id string) bool { return id == tc.parent },
		})
		if len(segs) != 1 || segs[0].Cwd != root {
			t.Fatalf("%s segments = %+v, want cwd %q", tc.id, segs, root)
		}
		records, _ := g.read(tc.id, agents.HistoryReadOptions{
			IncludeSupplemental: true,
			ParentPresent:       func(id string) bool { return id == tc.parent },
		})
		starts := named(records, semconv.TermaSessionStartEvent)
		if len(starts) != 1 || starts[0].str(semconv.TermaSessionParentIDKey) != tc.parent {
			t.Fatalf("%s start records = %+v, want parent %q", tc.id, starts, tc.parent)
		}
	}
	if segs := g.readSegments(quoted, agents.HistoryReadOptions{IncludeSupplemental: true}); len(segs) != 0 {
		t.Fatalf("quoted session unexpectedly placed: %+v", segs)
	}
}

func TestAntigravityHistorySubagentGenericStepMatchingAndConflicts(t *testing.T) {
	g := newHistoryRig(t)
	t3 := g.t3AppData("antigravity", "abc")
	repoA := hookruntest.InitRepo(t)
	repoB := hookruntest.InitRepo(t)
	const (
		realFirst  = "21111111222222223333333344444444"
		fakeSecond = "22222222333333334444444455555555"
		fakeFirst  = "23333333444444445555555566666666"
		realSecond = "24444444555555556666666677777777"
		contested  = "25555555666666667777777788888888"
	)
	genericSubagent := func(step int, id string) string {
		content, _ := json.Marshal("Created the following subagent:\n{\"conversationId\":\"" + id + "\"}\n")
		return `{"step_index":` + jsonNum(step) + `,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":"2026-11-28T09:55:05Z","content":` + string(content) + `}`
	}
	metaA, _ := json.Marshal(map[string]any{"cwd": repoA})
	metaB, _ := json.Marshal(map[string]any{"cwd": repoB})
	writeMeta(t, t3, histA, string(metaA))
	writeMeta(t, t3, histB, string(metaB))
	g.conversationIn(t3, histA,
		`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-11-28T09:55:00Z","content":"batch 1"}`,
		`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-28T09:55:01Z","model":"gemini-4-neon","input_tokens":10,"output_tokens":5,"tool_calls":[{"name":"invoke_subagent","args":{}},{"name":"run_command","args":{}}]}`,
		genericSubagent(2, realFirst),
		genericSubagent(3, fakeSecond),
		`{"step_index":4,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-28T09:55:02Z","model":"gemini-4-neon","input_tokens":10,"output_tokens":5,"tool_calls":[{"name":"run_command","args":{}},{"name":"invoke_subagent","args":{}}]}`,
		genericSubagent(5, fakeFirst),
		genericSubagent(6, realSecond),
		invokeSubagentsLine(7, contested),
	)
	g.conversationIn(t3, histB,
		`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-11-28T09:55:00Z","content":"claim contested"}`,
		`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-28T09:55:01Z","model":"gemini-4-neon","input_tokens":10,"output_tokens":5}`,
		invokeSubagentsLine(2, contested),
	)
	for _, id := range []string{realFirst, fakeSecond, fakeFirst, realSecond, contested} {
		g.conversationIn(t3, id,
			`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-11-28T09:55:09Z","content":"child"}`,
			`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-28T09:55:10Z","model":"gemini-4-neon","input_tokens":10,"output_tokens":5}`,
		)
	}

	discovered := g.discover()
	if discovered[realFirst].ParentSessionID != histA {
		t.Fatalf("realFirst parent = %q, want %q", discovered[realFirst].ParentSessionID, histA)
	}
	if discovered[realSecond].ParentSessionID != histA {
		t.Fatalf("realSecond parent = %q, want %q", discovered[realSecond].ParentSessionID, histA)
	}
	if discovered[fakeSecond].ParentSessionID != "" {
		t.Fatalf("non-invoke_subagent GENERIC step after invoke_subagent falsely linked parent %q", discovered[fakeSecond].ParentSessionID)
	}
	if discovered[fakeFirst].ParentSessionID != "" {
		t.Fatalf("non-invoke_subagent GENERIC step before invoke_subagent falsely linked parent %q", discovered[fakeFirst].ParentSessionID)
	}
	if discovered[contested].ParentSessionID != "" {
		t.Fatalf("contested child falsely resolved to parent %q", discovered[contested].ParentSessionID)
	}
	if segs := g.readSegments(contested, agents.HistoryReadOptions{IncludeSupplemental: true}); len(segs) != 0 {
		t.Fatalf("contested child unexpectedly placed: %+v", segs)
	}
}

func TestAntigravitySummariesDBPrecedenceOverMeta(t *testing.T) {
	g := newHistoryRig(t)
	t3 := g.t3AppData("antigravity", "precedence")
	dbRepo := hookruntest.InitRepo(t)
	pbRepo := hookruntest.InitRepo(t)
	metaRepo := hookruntest.InitRepo(t)
	conflictRepo := hookruntest.InitRepo(t)

	const (
		dbWinsID      = "30000000-0000-4000-8000-000000000001"
		pbWinsID      = "30000000-0000-4000-8000-000000000002"
		dbConflictID  = "30000000-0000-4000-8000-000000000003"
		metaOnlyID    = "30000000-0000-4000-8000-000000000004"
		dbParentRowID = "30000000-0000-4000-8000-000000000005"
	)
	lines := []string{
		`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-11-28T09:55:00Z","content":"hello"}`,
		`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-28T09:55:01Z","model":"gemini-4-neon","input_tokens":10,"output_tokens":5}`,
	}
	metaJSON, _ := json.Marshal(map[string]any{"cwd": metaRepo})
	for _, id := range []string{dbWinsID, pbWinsID, dbConflictID, metaOnlyID, dbParentRowID} {
		g.conversationIn(t3, id, lines...)
		writeMeta(t, t3, id, string(metaJSON))
	}

	d := g.summariesDB(t3)
	d.put(dbWinsID, encodeSummary(antigravitySummary{workspaces: []antigravityWorkspace{repoWorkspace(dbRepo)}}), []string{dbRepo}, "", "")
	d.put(dbConflictID, encodeSummary(antigravitySummary{workspaces: []antigravityWorkspace{repoWorkspace(dbRepo), repoWorkspace(conflictRepo)}}), nil, "", "")
	d.put(dbParentRowID, nil, nil, dbWinsID, "research")
	g.summaryIn(t3, pbWinsID, antigravitySummary{workspaces: []antigravityWorkspace{repoWorkspace(pbRepo)}})

	if segs := g.readSegments(dbWinsID, agents.HistoryReadOptions{IncludeSupplemental: true}); len(segs) != 1 || segs[0].Cwd != dbRepo {
		t.Fatalf("dbWins segments = %+v, want cwd %q", segs, dbRepo)
	}
	if segs := g.readSegments(pbWinsID, agents.HistoryReadOptions{IncludeSupplemental: true}); len(segs) != 1 || segs[0].Cwd != pbRepo {
		t.Fatalf("pbWins segments = %+v, want cwd %q", segs, pbRepo)
	}
	if segs := g.readSegments(dbConflictID, agents.HistoryReadOptions{IncludeSupplemental: true}); len(segs) != 0 {
		t.Fatalf("conflicting DB summary fell back to .meta: %+v", segs)
	}
	if segs := g.readSegments(metaOnlyID, agents.HistoryReadOptions{IncludeSupplemental: true}); len(segs) != 1 || segs[0].Cwd != metaRepo {
		t.Fatalf("metaOnly segments = %+v, want cwd %q", segs, metaRepo)
	}

	records, _ := g.read(dbParentRowID, agents.HistoryReadOptions{
		IncludeSupplemental: true,
		ParentPresent:       func(id string) bool { return id == dbWinsID },
	})
	starts := named(records, semconv.TermaSessionStartEvent)
	if len(starts) != 1 || starts[0].str(semconv.TermaSessionParentIDKey) != dbWinsID || starts[0].str(semconv.GenAIAgentNameKey) != "research" {
		t.Fatalf("dbParentRow start = %+v, want parent %q and agent research", starts, dbWinsID)
	}
	if segs := g.readSegments(dbParentRowID, agents.HistoryReadOptions{IncludeSupplemental: true}); len(segs) != 1 || segs[0].Cwd != metaRepo {
		t.Fatalf("dbParentRow segments = %+v, want meta cwd %q", segs, metaRepo)
	}

	corruptAppData := g.t3AppData("antigravity", "corrupt-db")
	const corruptID = "30000000-0000-4000-8000-000000000006"
	transcript := g.conversationIn(corruptAppData, corruptID, lines...)
	writeMeta(t, corruptAppData, corruptID, string(metaJSON))
	corruptDB := filepath.Join(corruptAppData, antigravitySummariesDBName)
	if err := os.WriteFile(corruptDB, []byte("not a sqlite database at all, corrupted bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := g.discover()[corruptID]; got.CompanionReadError != corruptDB {
		t.Fatalf("corrupt DB CompanionReadError = %q, want %q", got.CompanionReadError, corruptDB)
	}
	f := agents.HistoryFile{SourceSystem: Agent{}.Name(), SessionID: corruptID, Path: transcript}
	if err := (Agent{}).ReadHistory(t.Context(), f, agents.HistoryReadOptions{IncludeSupplemental: true}, func(agents.HistorySegment) error {
		t.Fatal("corrupt DB should not emit segments from .meta")
		return nil
	}); err == nil {
		t.Fatal("corrupt DB ReadHistory succeeded, want error")
	}

	corruptPBAppData := g.t3AppData("antigravity", "corrupt-pb-parent-only-db")
	const (
		corruptPBParentID = "30000000-0000-4000-8000-000000000007"
		corruptPBChildID  = "30000000-0000-4000-8000-000000000008"
	)
	g.conversationIn(corruptPBAppData, corruptPBParentID, lines...)
	g.conversationIn(corruptPBAppData, corruptPBChildID, lines...)
	writeMeta(t, corruptPBAppData, corruptPBParentID, string(metaJSON))
	writeMeta(t, corruptPBAppData, corruptPBChildID, string(metaJSON))
	corruptPBDB := g.summariesDB(corruptPBAppData)
	corruptPBDB.put(corruptPBParentID, encodeSummary(antigravitySummary{workspaces: []antigravityWorkspace{repoWorkspace(dbRepo)}}), []string{dbRepo}, "", "")
	corruptPBDB.put(corruptPBChildID, nil, nil, corruptPBParentID, "research")
	if err := os.WriteFile(filepath.Join(corruptPBAppData, antigravitySummariesName), []byte{0xff, 0xff, 0xff}, 0o644); err != nil {
		t.Fatal(err)
	}
	gotChild := g.discover()[corruptPBChildID]
	if gotChild.CompanionReadError != "" {
		t.Fatalf("parent-only DB row with corrupt .pb got CompanionReadError = %q, want empty", gotChild.CompanionReadError)
	}
	if gotChild.ParentSessionID != corruptPBParentID {
		t.Fatalf("parent-only DB row with corrupt .pb ParentSessionID = %q, want %q", gotChild.ParentSessionID, corruptPBParentID)
	}
	if segs := g.readSegments(corruptPBChildID, agents.HistoryReadOptions{IncludeSupplemental: true}); len(segs) != 0 {
		t.Fatalf("parent-only DB row with corrupt .pb fell back to .meta: %+v", segs)
	}
}
