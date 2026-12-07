package antigravity

import (
	"os"
	"path/filepath"
	"slices"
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
	opts := agents.HistoryReadOptions{IncludeSupplemental: true, ParentPresent: func(string) bool { return true }, AdmitPath: admitUnder(root)}
	return g, root, opts
}

func admitUnder(root string) func(cwd, target string, isDir bool) bool {
	return func(cwd, target string, _ bool) bool {
		if !filepath.IsAbs(target) {
			target = filepath.Join(cwd, target)
		}
		rel, err := filepath.Rel(root, target)
		return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
	}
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

func TestAntigravityHistoryWithholdsExcludedRepositoryContent(t *testing.T) {
	g, root, opts := collectedRig(t)
	outside := excludedFile(t)
	write := `{"name":"write_file","args":{"Path":"` + hookruntest.InJSON(outside) + `"}}`
	g.conversation(histA,
		`{"step_index":0,"type":"USER_INPUT","created_at":"2026-11-20T16:00:00Z","content":"made-up prompt"}`,
		callLine(1, readCall(outside), write, readCall(filepath.Join(root, "x.txt"))),
		resultLine(2), resultLine(3), resultLine(4),
		callLine(5, readCall(filepath.Join(root, "y.txt"))),
		resultLine(6),
		replyLine(7))
	g.summary(histA, antigravitySummary{workspaces: []antigravityWorkspace{repoWorkspace(root)}})
	writeTitle(t, g.appData, histA, "made-up title")
	records, count := g.read(histA, opts)
	if count != len(records) {
		t.Fatalf("pass 2 sent %d records counting %d", len(records), count)
	}
	calls := byToolCallID(records, semconv.TermaToolCallEvent)
	for _, id := range []string{"step-2", "step-3"} {
		if _, ok := calls[id]; !ok {
			t.Fatalf("%s is missing: the call is still recorded, only its content is withheld", id)
		}
		if args, ok := calls[id].attr(semconv.GenAIToolCallArgumentsKey); ok {
			t.Errorf("%s sent the arguments of a call into an excluded repository: %v", id, args)
		}
	}
	for _, id := range []string{"step-4", "step-6"} {
		if _, ok := calls[id].attr(semconv.GenAIToolCallArgumentsKey); !ok {
			t.Errorf("%s, inside the collected checkout, lost its arguments", id)
		}
	}
	results := byToolCallID(records, semconv.TermaToolResultEvent)
	for _, id := range []string{"step-2", "step-3", "step-4"} {
		if _, ok := results[id]; ok {
			t.Errorf("%s sent a result from a batch that touched an excluded repository", id)
		}
	}
	if _, ok := results["step-6"]; !ok {
		t.Error("a result inside the collected checkout was dropped")
	}
	if named(records, semconv.TermaUserMessageEvent)[0].str(semconv.TermaMessageTextKey) == "" {
		t.Error("the prompt lost its text")
	}
	for _, kind := range []string{semconv.TermaAssistantMessageEvent, semconv.TermaSessionTitleEvent} {
		if len(named(records, kind)) == 0 {
			t.Errorf("no %s", kind)
		}
	}
	if _, estimate := g.read(histA, agents.HistoryReadOptions{}); estimate < count {
		t.Errorf("pass 1 counted %d, fewer than the %d pass 2 sent", estimate, count)
	}
	withoutAdmit := opts
	withoutAdmit.AdmitPath = nil
	records, _ = g.read(histA, withoutAdmit)
	for id, call := range byToolCallID(records, semconv.TermaToolCallEvent) {
		if _, ok := call.attr(semconv.GenAIToolCallArgumentsKey); ok && call.str(semconv.GenAIToolNameKey) == "read_file" {
			t.Errorf("%s sent a path tool's arguments with no way to check its path", id)
		}
	}
}

func TestAntigravityHistoryEmitsContentWithoutRoutingCallbackAndSkipsConflictingMultiRoot(t *testing.T) {
	g := newHistoryRig(t)
	root := hookruntest.InitRepo(t)
	g.fixture(histA, "t3_acp_transcript_content.jsonl")
	g.summary(histA, antigravitySummary{workspaces: []antigravityWorkspace{repoWorkspace(root)}})
	writeTitle(t, g.appData, histA, "made-up title")
	records, _ := g.read(histA, agents.HistoryReadOptions{IncludeSupplemental: true})
	for _, kind := range []string{semconv.TermaAssistantMessageEvent, semconv.TermaToolResultEvent, semconv.TermaSessionTitleEvent} {
		if len(named(records, kind)) == 0 {
			t.Errorf("no %s", kind)
		}
	}
	for _, key := range []string{semconv.TermaMessageTextKey, semconv.GenAIToolCallArgumentsKey} {
		if !slices.ContainsFunc(records, func(r historyRecord) bool { _, ok := r.attr(key); return ok }) {
			t.Errorf("no record kept %s", key)
		}
	}

	other := hookruntest.InitRepo(t)
	repointed := repoWorkspace(other)
	repointed.repoURL = repoWorkspace(root).repoURL
	twoOrigins := repoWorkspace(other)
	climbing := repoWorkspace(root)
	climbing.folder = root + string(filepath.Separator) + "link" + string(filepath.Separator) + ".."
	for name, ws := range map[string][]antigravityWorkspace{
		"a repointed second checkout": {repoWorkspace(root), repointed},
		"two recorded origins":        {repoWorkspace(root), twoOrigins},
		"a folder climbing with ..":   {climbing},
	} {
		t.Run(name, func(t *testing.T) {
			g.summary(histA, antigravitySummary{workspaces: ws})
			segs := g.readSegments(histA, agents.HistoryReadOptions{})
			if len(segs) != 1 || segs[0].Cwd != "" || segs[0].RecordCount == 0 {
				t.Fatalf("pass 1 = %+v, want one segment without a cwd", segs)
			}
			if records, _ := g.read(histA, agents.HistoryReadOptions{IncludeSupplemental: true}); len(records) != 0 {
				t.Errorf("pass 2 sent %d records", len(records))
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
	records, count := g.read(histA, opts)
	if _, estimate := g.read(histA, agents.HistoryReadOptions{}); estimate != count {
		t.Errorf("pass 1 counted %d, pass 2 sent %d", estimate, count)
	}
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

func TestAntigravityHistoryEmitsEditedPathsForUploaderNormalization(t *testing.T) {
	g, root, opts := collectedRig(t)
	edit := func(path string) string {
		return `{"name":"write_file","args":{"Path":"` + hookruntest.InJSON(path) + `"}}`
	}
	nested := filepath.Join(root, "vendor", "projectB", "file.go")
	g.conversation(histA,
		`{"step_index":0,"type":"USER_INPUT","created_at":"2026-11-20T16:00:00Z","content":"made-up"}`,
		callLine(1, edit(nested), edit("~/notes.txt"), edit("kept.go"), edit("failed.go")),
		resultLine(2), resultLine(3), resultLine(4),
		`{"step_index":5,"type":"GENERIC","status":"ERROR","created_at":"2026-11-20T16:00:05Z","content":"made-up"}`)
	g.summary(histA, antigravitySummary{workspaces: []antigravityWorkspace{repoWorkspace(root)}})
	records, _ := g.read(histA, opts)
	touched := byToolCallID(records, semconv.TermaFilesTouchedEvent)
	for id, want := range map[string]string{"step-2": nested, "step-3": "~/notes.txt", "step-4": "kept.go"} {
		paths, _ := touched[id].attr(semconv.TermaFilesPathsKey)
		if vals := paths.GetArrayValue().GetValues(); len(vals) != 1 || vals[0].GetStringValue() != want {
			t.Errorf("%s paths = %v, want %s", id, paths, want)
		}
	}
	if _, ok := touched["step-5"]; ok || len(touched) != 3 {
		t.Errorf("files touched = %d records, want the failed edit left out", len(touched))
	}
}

func TestAntigravityHistoryLinksChildToPresentParent(t *testing.T) {
	for _, tc := range []struct {
		name    string
		parent  string
		present func(string) bool
		want    bool
	}{
		{"present", histA, func(string) bool { return true }, true},
		{"not present", histA, func(string) bool { return false }, false},
		{"no lookup", histA, nil, false},
		{"its own parent", histB, func(string) bool { return true }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g, root, opts := collectedRig(t)
			g.fixture(histA, "transcript_subagent_parent.jsonl")
			g.fixture(histB, "transcript_subagent_child.jsonl")
			g.summary(histB, antigravitySummary{workspaces: []antigravityWorkspace{repoWorkspace(root)}, parentID: tc.parent, agentName: "research"})
			asked := ""
			opts.ParentPresent = nil
			if present := tc.present; present != nil {
				opts.ParentPresent = func(id string) bool { asked = id; return present(id) }
			}
			start := named(g.replayed(histB, opts), semconv.TermaSessionStartEvent)[0]
			if got, want := start.str(semconv.TermaSessionParentIDKey), map[bool]string{true: histA}[tc.want]; got != want {
				t.Errorf("parent = %q, want %q", got, want)
			}
			if want := map[bool]string{true: histA}[tc.present != nil && tc.parent == histA]; asked != want {
				t.Errorf("asked about %q, want %q", asked, want)
			}
			if got := start.str(semconv.GenAIAgentNameKey) == "research"; got != tc.want {
				t.Errorf("agent name = %q", start.str(semconv.GenAIAgentNameKey))
			}
			g.summary(histA, antigravitySummary{workspaces: []antigravityWorkspace{repoWorkspace(root)}})
			starts := named(g.replayed(histA, opts), semconv.TermaSessionStartEvent)
			if len(starts) != 1 || starts[0].str(semconv.TermaSessionParentIDKey) != "" {
				t.Errorf("the parent replay started %d sessions", len(starts))
			}
		})
	}
}

func (g *historyRig) replayed(id string, opts agents.HistoryReadOptions) []historyRecord {
	records, _ := g.read(id, opts)
	return records
}
