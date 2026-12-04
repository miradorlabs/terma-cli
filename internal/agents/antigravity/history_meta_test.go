package antigravity

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/agents"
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
	attachments := t.TempDir()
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
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := "meta-" + tc.name
			writeMeta(t, t3, id, tc.body)
			if cwd, ok := readAntigravityMetaCwd(t3, id); ok {
				t.Errorf("accepted unsafe meta (%s): %q", tc.name, cwd)
			}
		})
	}
	link := filepath.Join(t3, "conversations", "meta-link.meta")
	if os.Symlink(realMeta, link) == nil {
		if cwd, ok := readAntigravityMetaCwd(t3, "meta-link"); ok {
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
