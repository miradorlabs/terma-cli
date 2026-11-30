package antigravity

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

func collectedRig(t *testing.T) (*historyRig, string, agents.HistoryReadOptions) {
	t.Helper()
	g := newHistoryRig(t)
	root := hookruntest.InitRepo(t)
	opts := agents.HistoryReadOptions{IncludeSupplemental: true, RoutesWith: policyRoutes(hookruntest.Admitting(root)), ParentPresent: func(string) bool { return true }}
	return g, root, opts
}

func TestAntigravityHistoryReplaysTheTurnsFixture(t *testing.T) {
	g, root, opts := collectedRig(t)
	g.fixture(histA, "transcript_turns.jsonl")
	g.summary(histA, antigravitySummary{workspaces: []antigravityWorkspace{repoWorkspace(root)}})
	records, count := g.read(histA, opts)
	_, estimate := g.read(histA, agents.HistoryReadOptions{})
	if count != len(records) || estimate != count {
		t.Fatalf("pass 2 sent %d records in segments counting %d; pass 1 counted %d", len(records), count, estimate)
	}
	want := []string{semconv.TermaSessionStartEvent, semconv.TermaSessionObservationEvent, semconv.TermaUserMessageEvent, semconv.TermaModelCallEvent}
	for i, name := range want {
		if records[i].name != name {
			t.Fatalf("record %d = %s, want %s", i, records[i].name, name)
		}
	}
	for i, r := range records {
		if i > 0 && r.nanos <= records[i-1].nanos {
			t.Fatalf("record %d (%s) at %d is not after %d", i, r.name, r.nanos, records[i-1].nanos)
		}
		if r.attrs[0].GetKey() != semconv.SessionIDKey || r.attrs[0].GetValue().GetStringValue() != histA {
			t.Fatalf("record %d starts with %s", i, r.attrs[0].GetKey())
		}
		if _, ok := r.attr(hookrun.AttrProjectID); ok {
			t.Fatalf("record %d carries the project id", i)
		}
	}
	if first := time.Unix(0, int64(records[0].nanos)).UTC(); !first.Equal(time.Date(2026, 11, 20, 16, 51, 47, 0, time.UTC)) {
		t.Errorf("first record at %s, want the transcript's first created_at", first)
	}
	turns := named(records, semconv.TermaSessionObservationEvent)
	if len(turns) != 4 || turns[0].str(semconv.TermaTurnIDKey) != "turn-1" || turns[1].str(semconv.TermaTurnIDKey) != "turn-8" {
		t.Fatalf("turns = %d, first %q, second %q", len(turns), turns[0].str(semconv.TermaTurnIDKey), turns[1].str(semconv.TermaTurnIDKey))
	}
	if got := turns[0].str(semconv.TermaObservationIDKey); got != hookrun.EvidenceID(histA+"\x00PreInvocation\x00turn-1") {
		t.Errorf("observation id = %q", got)
	}
	if got := turns[0].str(semconv.GenAIRequestModelKey); got != "gemini-3.8-flash-low" {
		t.Errorf("turn model = %q", got)
	}
	calls := byToolCallID(records, semconv.TermaToolCallEvent)
	if calls["step-15"].str(semconv.TermaOperationStatusKey) != "error" || calls["step-2"].str(semconv.TermaOperationStatusKey) != "completed" {
		t.Errorf("statuses: step-15 %q, step-2 %q", calls["step-15"].str(semconv.TermaOperationStatusKey), calls["step-2"].str(semconv.TermaOperationStatusKey))
	}
	if _, ok := calls["step-2"].attr(semconv.GenAIToolCallArgumentsKey); !ok {
		t.Error("a call inside the collected checkout lost its arguments")
	}
	touched := byToolCallID(records, semconv.TermaFilesTouchedEvent)
	if len(touched) != 2 || touched["step-2"].str(semconv.GenAIToolNameKey) != "write_file" || touched["step-10"].str(semconv.GenAIToolNameKey) != "edit_file" {
		t.Fatalf("files touched = %v", touched)
	}
	paths, _ := touched["step-2"].attr(semconv.TermaFilesPathsKey)
	if vals := paths.GetArrayValue().GetValues(); len(vals) != 1 || vals[0].GetStringValue() != "a.txt" {
		t.Errorf("paths = %v", paths)
	}
	if len(named(records, semconv.TermaAssistantMessageEvent)) == 0 || len(named(records, semconv.TermaToolResultEvent)) == 0 {
		t.Error("replies or results missing for a collected workspace")
	}
	if prompt := named(records, semconv.TermaUserMessageEvent)[0]; prompt.str(semconv.TermaMessageIDKey) != "step-0" {
		t.Errorf("prompt id = %q", prompt.str(semconv.TermaMessageIDKey))
	}
}

func TestAntigravityHistoryPromptlessSubagentOpensTurnZero(t *testing.T) {
	g, root, opts := collectedRig(t)
	g.fixture(histB, "transcript_subagent_child.jsonl")
	g.summary(histB, antigravitySummary{workspaces: []antigravityWorkspace{repoWorkspace(root)}})
	records, _ := g.read(histB, opts)
	if len(records) < 3 || records[0].name != semconv.TermaSessionStartEvent || records[1].name != semconv.TermaSessionObservationEvent || records[2].name != semconv.TermaModelCallEvent {
		t.Fatalf("first records = %v", records[:min(3, len(records))])
	}
	if records[1].str(semconv.TermaTurnIDKey) != "turn-0" || records[0].str(semconv.GenAIRequestModelKey) != "gemini-3.8-flash-high" {
		t.Errorf("turn %q, model %q", records[1].str(semconv.TermaTurnIDKey), records[0].str(semconv.GenAIRequestModelKey))
	}
	if len(named(records, semconv.TermaSessionStartEvent)) != 1 {
		t.Error("more than one session start")
	}
}

func TestAntigravityHistoryWithoutTimestampsIsEmpty(t *testing.T) {
	g, root, opts := collectedRig(t)
	g.conversation(histA,
		`{"step_index":0,"type":"USER_INPUT","content":"made-up"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","model":"m","content":"made-up"}`)
	g.summary(histA, antigravitySummary{workspaces: []antigravityWorkspace{repoWorkspace(root)}})
	if records, count := g.read(histA, opts); len(records) != 0 || count != 0 {
		t.Fatalf("records = %d, count %d", len(records), count)
	}
	if _, count := g.read(histA, agents.HistoryReadOptions{}); count != 0 {
		t.Fatalf("pass 1 counted %d", count)
	}
}

func TestAntigravityHistoryToolCallsFollowTheirResults(t *testing.T) {
	g, root, opts := collectedRig(t)
	edit := `{"name":"edit_file","args":{"Path":"a.txt"}}`
	g.conversation(histA,
		`{"step_index":0,"type":"USER_INPUT","created_at":"2026-11-20T16:00:00Z","content":"made-up"}`,
		callLine(1, edit, edit, readCall("a.txt")),
		`{"step_index":2,"type":"GENERIC","status":"ERROR","created_at":"2026-11-20T16:00:01Z","content":"made-up"}`,
		`{"step_index":3,"type":"GENERIC","status":"DONE","created_at":"2026-11-20T16:00:02Z","content":"made-up"}`,
		`{"step_index":4,"type":"GENERIC","status":"DONE","created_at":"2026-11-20T16:00:03Z","content":"made-up"}`,
		`{"step_index":5,"type":"GENERIC","status":"DONE","created_at":"2026-11-20T16:00:04Z","content":"made-up extra result"}`,
		callLine(6, edit),
		replyLine(7),
		`{"step_index":8,"type":"GENERIC","status":"DONE","created_at":"2026-11-20T16:00:05Z","content":"made-up stray"}`)
	g.summary(histA, antigravitySummary{workspaces: []antigravityWorkspace{repoWorkspace(root)}})
	records, _ := g.read(histA, opts)
	calls := byToolCallID(records, semconv.TermaToolCallEvent)
	if len(calls) != 3 || calls["step-2"].str(semconv.TermaOperationStatusKey) != "error" || calls["step-4"].str(semconv.GenAIToolNameKey) != "read_file" {
		t.Fatalf("calls = %v", calls)
	}
	touched := byToolCallID(records, semconv.TermaFilesTouchedEvent)
	if _, failed := touched["step-2"]; failed || len(touched) != 1 {
		t.Errorf("files touched = %v, want only step-3", touched)
	}
	results := byToolCallID(records, semconv.TermaToolResultEvent)
	if _, ok := results["step-5"]; !ok {
		t.Error("a result after the calls ran out was dropped")
	}
	if _, ok := results["step-8"]; ok {
		t.Error("a stray result outside a batch was sent")
	}
	if _, ok := calls["step-8"]; ok {
		t.Error("an unexecuted call was sent")
	}
}

func TestAntigravityHistoryPairsOutOfOrderPlannerLines(t *testing.T) {
	g, root, opts := collectedRig(t)
	run := `{"name":"run_command","args":{"CommandLine":"made-up"}}`
	g.conversation(histA,
		`{"step_index":0,"type":"USER_INPUT","created_at":"2026-11-20T16:00:00Z","content":"made-up"}`,
		callLine(1, run),
		`{"step_index":2,"type":"GENERIC","status":"DONE","created_at":"2026-11-20T16:00:01Z","content":"made-up"}`,
		`{"step_index":5,"type":"GENERIC","status":"DONE","created_at":"2026-11-20T16:00:02Z","content":"made-up"}`,
		callLine(3, readCall("a.txt"), readCall("b.txt")),
		`{"step_index":6,"type":"GENERIC","status":"DONE","created_at":"2026-11-20T16:00:03Z","content":"made-up"}`,
		`{"step_index":7,"type":"GENERIC","status":"DONE","created_at":"2026-11-20T16:00:04Z","content":"made-up"}`)
	g.summary(histA, antigravitySummary{workspaces: []antigravityWorkspace{repoWorkspace(root)}})
	records, _ := g.read(histA, opts)
	calls := byToolCallID(records, semconv.TermaToolCallEvent)
	if calls["step-6"].str(semconv.GenAIToolNameKey) != "read_file" || calls["step-7"].str(semconv.GenAIToolNameKey) != "read_file" {
		t.Fatalf("calls = %v", calls)
	}
	if len(named(records, semconv.TermaModelCallEvent)) != 1 {
		t.Error("the late planner line was emitted again")
	}
}

func TestAntigravityHistoryRefusesCrossRepositoryCallsAndTaintsTheirBatch(t *testing.T) {
	g, root, opts := collectedRig(t)
	outside := excludedFile(t)
	g.conversation(histA,
		`{"step_index":0,"type":"USER_INPUT","created_at":"2026-11-20T16:00:00Z","content":"made-up"}`,
		callLine(1, readCall(outside), readCall(filepath.Join(root, "x.txt"))),
		resultLine(2), resultLine(3),
		callLine(4, readCall(filepath.Join(root, "x.txt"))),
		resultLine(5))
	g.summary(histA, antigravitySummary{workspaces: []antigravityWorkspace{repoWorkspace(root)}})
	records, _ := g.read(histA, opts)
	calls := byToolCallID(records, semconv.TermaToolCallEvent)
	if _, ok := calls["step-2"].attr(semconv.GenAIToolCallArgumentsKey); ok {
		t.Error("the refused call kept its arguments")
	}
	if _, ok := calls["step-3"].attr(semconv.GenAIToolCallArgumentsKey); !ok {
		t.Error("the allowed sibling lost its arguments")
	}
	results := byToolCallID(records, semconv.TermaToolResultEvent)
	if len(results) != 1 {
		t.Fatalf("results = %v, want only step-5 outside the tainted batch", results)
	}
	if _, ok := results["step-5"]; !ok {
		t.Error("a clean batch lost its result")
	}
}

func TestAntigravityHistoryWithholdsContentWhenAWorkspaceIsNotCollected(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(g *historyRig, root string) (antigravitySummary, agents.HistoryReadOptions)
	}{
		{"an excluded second workspace", func(g *historyRig, root string) (antigravitySummary, agents.HistoryReadOptions) {
			other := hookruntest.InitRepo(t)
			ws := repoWorkspace(other)
			ws.repoURL = repoWorkspace(root).repoURL
			return antigravitySummary{workspaces: []antigravityWorkspace{repoWorkspace(root), ws}}, agents.HistoryReadOptions{IncludeSupplemental: true, RoutesWith: policyRoutes(hookruntest.Admitting(root))}
		}},
		{"no routing", func(g *historyRig, root string) (antigravitySummary, agents.HistoryReadOptions) {
			return antigravitySummary{workspaces: []antigravityWorkspace{repoWorkspace(root)}}, agents.HistoryReadOptions{IncludeSupplemental: true}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newHistoryRig(t)
			root := hookruntest.InitRepo(t)
			g.fixture(histA, "t3_acp_transcript_content.jsonl")
			s, opts := tc.setup(g, root)
			g.summary(histA, s)
			writeTitle(t, g.appData, histA, "made-up title")
			records, _ := g.read(histA, opts)
			if len(records) == 0 || len(named(records, semconv.TermaModelCallEvent)) == 0 {
				t.Fatal("metadata was dropped with the content")
			}
			for _, kind := range []string{semconv.TermaAssistantMessageEvent, semconv.TermaToolResultEvent, semconv.TermaSessionTitleEvent} {
				if n := len(named(records, kind)); n != 0 {
					t.Errorf("%d %s records left", n, kind)
				}
			}
			for _, r := range records {
				for _, key := range []string{semconv.TermaMessageTextKey, semconv.GenAIToolCallArgumentsKey} {
					if _, ok := r.attr(key); ok {
						t.Errorf("%s kept %s", r.name, key)
					}
				}
			}
		})
	}
}

func writeTitle(t *testing.T, appData, id, title string) string {
	t.Helper()
	path := filepath.Join(appData, "annotations", id+".pbtxt")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`title: "`+title+`"`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestAntigravityHistoryTitleIsCutAndStampedFromTheTranscript(t *testing.T) {
	g, root, opts := collectedRig(t)
	g.fixture(histA, "transcript_turns.jsonl")
	g.summary(histA, antigravitySummary{workspaces: []antigravityWorkspace{repoWorkspace(root)}})
	path := writeTitle(t, g.appData, histA, strings.Repeat("é", 200))
	viewed := time.Now().Add(24 * time.Hour)
	if err := os.Chtimes(path, viewed, viewed); err != nil {
		t.Fatal(err)
	}
	records, _ := g.read(histA, opts)
	last := records[len(records)-1]
	if last.name != semconv.TermaSessionTitleEvent {
		t.Fatalf("last record = %s, want the title", last.name)
	}
	if title := last.str(semconv.TermaSessionTitleKey); len(title) > hookrun.TitleMaxBytes || !strings.HasPrefix(title, "éé") {
		t.Errorf("title is %d bytes", len(title))
	}
	if at := time.Unix(0, int64(last.nanos)); at.After(time.Date(2026, 11, 21, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("title stamped at %s, from the annotation's mtime", at)
	}
	if files := g.discover(); !files[histA].ModTime.Before(viewed.Add(-time.Hour)) {
		t.Error("viewing a conversation moved its ModTime")
	}
}

func TestAntigravityStepsRefuseASymlinkedTranscript(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target.jsonl")
	if err := os.WriteFile(target, []byte(resultLine(0)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, antigravityTranscriptName)
	if err := os.Symlink(target, link); err != nil {
		t.Skip("no symlinks here")
	}
	if hookrun.EvidenceOpenFlags == 0 {
		t.Skip("no O_NOFOLLOW here")
	}
	if _, err := readAntigravitySteps(t.Context(), link, antigravityCallState{Step: -1}, -1, nil, func(antigravityStep) bool { return true }); err == nil {
		t.Fatal("read through a symlink")
	}
}

func TestAntigravityHistoryTouchesOnlyCollectedFiles(t *testing.T) {
	g, root, opts := collectedRig(t)
	if err := os.MkdirAll(filepath.Join(root, "vendor"), 0o755); err != nil {
		t.Fatal(err)
	}
	edit := func(path string) string {
		return `{"name":"write_file","args":{"Path":"` + hookruntest.InJSON(path) + `"}}`
	}
	g.conversation(histA,
		`{"step_index":0,"type":"USER_INPUT","created_at":"2026-11-20T16:00:00Z","content":"made-up"}`,
		callLine(1, edit(filepath.Join(root, "vendor", "teamB", "file.go")), edit("~/notes.txt"), edit("kept.go")),
		resultLine(2), resultLine(3), resultLine(4))
	g.summary(histA, antigravitySummary{workspaces: []antigravityWorkspace{repoWorkspace(root)}})
	records, _ := g.read(histA, opts)
	touched := byToolCallID(records, semconv.TermaFilesTouchedEvent)
	if len(touched) != 1 {
		t.Fatalf("files touched = %v, want only the collected file", touched)
	}
	paths, _ := touched["step-4"].attr(semconv.TermaFilesPathsKey)
	if vals := paths.GetArrayValue().GetValues(); len(vals) != 1 || vals[0].GetStringValue() != "kept.go" {
		t.Errorf("paths = %v", paths)
	}
}
