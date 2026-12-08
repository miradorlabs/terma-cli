package claude

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
)

type claudeTestEvent struct {
	name  string
	attrs map[string]string
}

func readClaudeTestEvents(t *testing.T, file agents.HistoryFile) ([]claudeTestEvent, []agents.HistorySegment) {
	t.Helper()
	var events []claudeTestEvent
	var segs []agents.HistorySegment
	err := (Agent{}).ReadHistory(context.Background(), file, agents.HistoryReadOptions{IncludeSupplemental: true}, func(seg agents.HistorySegment) error {
		segs = append(segs, seg)
		for _, rl := range seg.NativeLogs.GetResourceLogs() {
			for _, sl := range rl.GetScopeLogs() {
				for _, lr := range sl.GetLogRecords() {
					attrs := map[string]string{}
					for _, kv := range lr.GetAttributes() {
						attrs[kv.GetKey()] = kv.GetValue().GetStringValue()
					}
					events = append(events, claudeTestEvent{name: attrs["event.name"], attrs: attrs})
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return events, segs
}

func countClaudeEvents(events []claudeTestEvent, agentID string) map[string]int {
	counts := map[string]int{}
	for _, ev := range events {
		if ev.attrs["agent_id"] == agentID {
			counts[ev.name]++
		}
	}
	return counts
}

func writeClaudeTranscript(t *testing.T, path string, lines []string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-3 * time.Hour)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
}

func copyClaudeFixture(t *testing.T, name, dst string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "history_fork", name))
	if err != nil {
		t.Fatal(err)
	}
	writeClaudeTranscript(t, dst, strings.Split(strings.TrimSuffix(string(data), "\n"), "\n"))
}

func TestClaudeRealForkAndSubagentTranscripts(t *testing.T) {
	cfgDir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", cfgDir)
	const parentID = "07915f0d-9c35-4139-8f1f-a7f7009064e6"
	const forkID = "9ca15ac1-315b-4a4a-b44e-b1197a09da58"
	const subagentID = "ad2cb76c8b9fe5d78"
	projDir := filepath.Join(cfgDir, "projects", "-work-fork-demo")
	copyClaudeFixture(t, "parent.jsonl", filepath.Join(projDir, parentID+".jsonl"))
	copyClaudeFixture(t, "fork.jsonl", filepath.Join(projDir, forkID+".jsonl"))
	copyClaudeFixture(t, "agent-"+subagentID+".jsonl", filepath.Join(projDir, parentID, "subagents", "agent-"+subagentID+".jsonl"))

	files, err := (Agent{}).DiscoverHistory(context.Background(), agents.HistoryDiscoverOptions{Now: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]agents.HistoryFile{}
	for _, f := range files {
		byID[f.SessionID] = f
	}
	if len(byID) != 2 || len(byID[parentID].ExtraPaths) != 1 || len(byID[forkID].ExtraPaths) != 0 {
		t.Fatalf("discovered %+v, want the parent with one subagent file and the fork with none", files)
	}

	forkEvents, _ := readClaudeTestEvents(t, byID[forkID])
	if got := countClaudeEvents(forkEvents, ""); len(got) != 3 || got["user_prompt"] != 1 || got["api_request"] != 1 || got["assistant_response"] != 1 {
		t.Errorf("fork events = %v, want only the post-fork turn: user_prompt=1 api_request=1 assistant_response=1", got)
	}
	for _, ev := range forkEvents {
		if ev.attrs["session.id"] != forkID {
			t.Errorf("fork %s has session.id %q, want %q", ev.name, ev.attrs["session.id"], forkID)
		}
		if ev.name == "user_prompt" && ev.attrs["prompt"] != "Reply with exactly: FORKED" {
			t.Errorf("fork user_prompt = %q, want the post-fork prompt", ev.attrs["prompt"])
		}
	}

	parentEvents, _ := readClaudeTestEvents(t, byID[parentID])
	sub := countClaudeEvents(parentEvents, subagentID)
	if sub["user_prompt"] != 0 || sub["api_request"] != 2 || sub["tool_result"] != 1 || sub["assistant_response"] != 1 {
		t.Errorf("subagent events = %v, want user_prompt=0 api_request=2 tool_result=1 assistant_response=1", sub)
	}
	main := countClaudeEvents(parentEvents, "")
	if main["user_prompt"] == 0 || main["api_request"] != 3 || main["tool_result"] != 1 {
		t.Errorf("parent main-thread events = %v, want user prompts, api_request=3 tool_result=1", main)
	}
	for _, ev := range parentEvents {
		if ev.name == "user_prompt" && strings.Contains(ev.attrs["prompt"], "Run the shell command 'echo SUBAGENT_RAN'") {
			t.Errorf("the subagent's task brief was uploaded as a user_prompt: %v", ev.attrs)
		}
	}
}

func TestClaudeForkShapesSkipCopiedParentEntries(t *testing.T) {
	const origID = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	const forkID = "11111111-2222-3333-4444-555555555555"
	line := func(typ, sid, extra, body string) string {
		return `{"type":"` + typ + `","sessionId":"` + sid + `","cwd":"/work/repo-a","gitBranch":"feature-branch","timestamp":"2026-11-20T10:00:00Z"` + extra + `,"message":` + body + `}`
	}
	copied := func(sid, userExtra, asstExtra string) []string {
		return []string{
			line("user", sid, `,"uuid":"cu1"`+userExtra, `{"role":"user","content":"COPIED_PROMPT"}`),
			line("assistant", sid, `,"uuid":"ca1","requestId":"r-copied-1"`+asstExtra, `{"id":"cm1","role":"assistant","model":"claude-opus-5-5","stop_reason":"tool_use","content":[{"type":"tool_use","id":"tu-copied","name":"Bash","input":{"command":"COPIED_CMD"}}],"usage":{"input_tokens":1000,"output_tokens":500}}`),
			line("user", sid, `,"uuid":"cu2"`+userExtra, `{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu-copied","content":"COPIED_TOOL_OUT"}]}`),
			line("user", sid, `,"uuid":"cu3"`+userExtra, `{"role":"user","content":[{"type":"text","text":"COPIED_BLOCK_PROMPT"}]}`),
			line("assistant", sid, `,"uuid":"ca2","requestId":"r-copied-2"`+asstExtra, `{"id":"cm2","role":"assistant","model":"claude-opus-5-5","stop_reason":"end_turn","content":[{"type":"text","text":"COPIED_REPLY"}],"usage":{"input_tokens":1000,"output_tokens":500}}`),
		}
	}
	fresh := []string{
		line("user", forkID, `,"uuid":"nu1"`, `{"role":"user","content":"NEW_PROMPT"}`),
		line("assistant", forkID, `,"uuid":"na1","requestId":"r-new-1"`, `{"id":"nm1","role":"assistant","model":"claude-opus-5-5","stop_reason":"tool_use","content":[{"type":"tool_use","id":"tu-new","name":"Bash","input":{"command":"NEW_CMD"}}],"usage":{"input_tokens":10,"output_tokens":5}}`),
		line("user", forkID, `,"uuid":"nu2"`, `{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu-new","content":"NEW_TOOL_OUT"}]}`),
		line("assistant", forkID, `,"uuid":"na2","requestId":"r-new-2"`, `{"id":"nm2","role":"assistant","model":"claude-opus-5-5","stop_reason":"end_turn","content":[{"type":"text","text":"NEW_REPLY"}],"usage":{"input_tokens":20,"output_tokens":7}}`),
		line("user", forkID, `,"uuid":"nu3"`, `{"role":"user","content":"TRAILING_PROMPT"}`),
	}
	shapes := map[string][]string{
		"legacy copies keep the parent sessionId": copied(origID, "", ""),
		"fork-session marks copied assistants":    copied(forkID, "", `,"requestSessionId":"`+origID+`"`),
		"branch marks every copied line":          copied(forkID, `,"forkedFrom":{"sessionId":"`+origID+`","messageUuid":"x"}`, `,"requestSessionId":"`+origID+`","forkedFrom":{"sessionId":"`+origID+`","messageUuid":"y"}`),
		"older branch marks only forkedFrom":      copied(forkID, `,"forkedFrom":{"sessionId":"`+origID+`","messageUuid":"x"}`, `,"forkedFrom":{"sessionId":"`+origID+`","messageUuid":"y"}`),
	}
	for name, prefix := range shapes {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, forkID+".jsonl")
			writeClaudeTranscript(t, path, append(append([]string{}, prefix...), fresh...))
			events, segs := readClaudeTestEvents(t, agents.HistoryFile{SourceSystem: "claude", SessionID: forkID, Path: path})
			var prompts, requests []string
			for _, ev := range events {
				if ev.attrs["session.id"] != forkID {
					t.Errorf("%s has session.id %q, want %q", ev.name, ev.attrs["session.id"], forkID)
				}
				for _, v := range ev.attrs {
					if strings.Contains(v, "COPIED_") {
						t.Errorf("copied parent content %q re-uploaded in %s", v, ev.name)
					}
				}
				switch ev.name {
				case "user_prompt":
					prompts = append(prompts, ev.attrs["prompt"])
				case "api_request":
					requests = append(requests, ev.attrs["request_id"])
				}
			}
			if strings.Join(prompts, ",") != "NEW_PROMPT,TRAILING_PROMPT" {
				t.Errorf("user prompts = %v, want [NEW_PROMPT TRAILING_PROMPT]", prompts)
			}
			if strings.Join(requests, ",") != "r-new-1,r-new-2" {
				t.Errorf("api requests = %v, want [r-new-1 r-new-2]", requests)
			}
			if got := countClaudeEvents(events, "")["tool_result"]; got != 1 {
				t.Errorf("tool_result count = %d, want 1", got)
			}
			if len(segs) != 1 || segs[0].FallbackBranch != "feature-branch" {
				t.Errorf("segments = %+v, want one with FallbackBranch=feature-branch", segs)
			}

			onlyCopied := filepath.Join(dir, "only-copied.jsonl")
			writeClaudeTranscript(t, onlyCopied, prefix)
			if events, segs := readClaudeTestEvents(t, agents.HistoryFile{SourceSystem: "claude", SessionID: forkID, Path: onlyCopied}); len(events) != 0 || len(segs) != 0 {
				t.Errorf("a fork with only copied entries emitted %d segments and %d records, want none", len(segs), len(events))
			}
		})
	}
}

func TestClaudeSubagentBriefsAreNotUserPrompts(t *testing.T) {
	t.Parallel()
	const sid = "33333333-4444-5555-6666-777777777777"
	dir := t.TempDir()
	mainPath := filepath.Join(dir, sid+".jsonl")
	subPath := filepath.Join(dir, sid, "subagents", "agent-a1.jsonl")
	line := func(typ, extra, body string) string {
		return `{"type":"` + typ + `","sessionId":"` + sid + `","cwd":"/work/repo-a","timestamp":"2026-11-20T10:00:00Z"` + extra + `,"message":` + body + `}`
	}
	writeClaudeTranscript(t, mainPath, []string{
		line("user", `,"uuid":"m-u1","promptId":"p-1"`, `{"role":"user","content":"HUMAN_PROMPT"}`),
		line("assistant", `,"uuid":"m-a1","requestId":"r-main-1"`, `{"id":"mm1","role":"assistant","model":"claude-opus-5-5","stop_reason":"tool_use","content":[{"type":"tool_use","id":"tu-agent","name":"Agent","input":{"prompt":"do it"}}],"usage":{"input_tokens":10,"output_tokens":5}}`),
		line("user", `,"uuid":"m-u2"`, `{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu-agent","content":"agent done"}]}`),
		line("assistant", `,"uuid":"m-a2","requestId":"r-main-2"`, `{"id":"mm2","role":"assistant","model":"claude-opus-5-5","stop_reason":"end_turn","content":[{"type":"text","text":"MAIN_REPLY"}],"usage":{"input_tokens":10,"output_tokens":5}}`),
	})
	writeClaudeTranscript(t, subPath, []string{
		line("user", `,"uuid":"s-u1","agentId":"a1","isSidechain":true`, `{"role":"user","content":"SUBAGENT_BRIEF_STRING"}`),
		line("assistant", `,"uuid":"s-a1","agentId":"a1","requestId":"r-sub-1"`, `{"id":"sm1","role":"assistant","model":"claude-haiku-5-5","stop_reason":"tool_use","content":[{"type":"tool_use","id":"tu-sub","name":"Bash","input":{"command":"echo hi"}}],"usage":{"input_tokens":30,"output_tokens":9}}`),
		line("user", `,"uuid":"s-u2","agentId":"a1","permissionDecision":{"decision":"accept","source":"config"}`, `{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu-sub","content":"hi"}]}`),
		line("user", `,"uuid":"s-u3","agentId":"a1"`, `{"role":"user","content":[{"type":"text","text":"SUBAGENT_BRIEF_BLOCKS"}]}`),
		line("assistant", `,"uuid":"s-a2","agentId":"a1","requestId":"r-sub-2"`, `{"id":"sm2","role":"assistant","model":"claude-haiku-5-5","stop_reason":"end_turn","content":[{"type":"text","text":"SUBAGENT_REPLY"}],"usage":{"input_tokens":40,"output_tokens":11}}`),
	})
	events, _ := readClaudeTestEvents(t, agents.HistoryFile{SourceSystem: "claude", SessionID: sid, Path: mainPath, ExtraPaths: []string{subPath}})
	var prompts []string
	for _, ev := range events {
		if ev.name == "user_prompt" {
			prompts = append(prompts, ev.attrs["prompt"]+"/"+ev.attrs["agent_id"])
		}
	}
	if strings.Join(prompts, ",") != "HUMAN_PROMPT/" {
		t.Fatalf("user prompts = %v, want only the human prompt with no agent_id", prompts)
	}
	sub := countClaudeEvents(events, "a1")
	if sub["api_request"] != 2 || sub["tool_result"] != 1 || sub["tool_decision"] != 1 || sub["assistant_response"] != 1 || sub["user_prompt"] != 0 {
		t.Fatalf("subagent events = %v, want api_request=2 tool_result=1 tool_decision=1 assistant_response=1 and no user_prompt", sub)
	}
	main := countClaudeEvents(events, "")
	if main["api_request"] != 2 || main["tool_result"] != 1 || main["assistant_response"] != 1 {
		t.Fatalf("main events = %v, want api_request=2 tool_result=1 assistant_response=1", main)
	}
}

func TestClaudeForkCutAtAParentPromptUploadsOnlyTheNewPrompt(t *testing.T) {
	t.Parallel()
	const origID = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	const forkID = "11111111-2222-3333-4444-555555555555"
	line := func(typ, extra, body string) string {
		return `{"type":"` + typ + `","sessionId":"` + forkID + `","cwd":"/work/repo-a","timestamp":"2026-11-20T10:00:00Z"` + extra + `,"message":` + body + `}`
	}
	path := filepath.Join(t.TempDir(), forkID+".jsonl")
	writeClaudeTranscript(t, path, []string{
		line("user", `,"uuid":"cu1","promptId":"p-new"`, `{"role":"user","content":"COPIED_FIRST_PROMPT"}`),
		line("assistant", `,"uuid":"ca1","requestId":"r-copied","requestSessionId":"`+origID+`"`, `{"id":"cm1","role":"assistant","model":"claude-opus-5-5","stop_reason":"end_turn","content":[{"type":"text","text":"COPIED_REPLY"}],"usage":{"input_tokens":1000,"output_tokens":500}}`),
		line("user", `,"uuid":"cu2","promptId":"p-new"`, `{"role":"user","content":"COPIED_SECOND_PROMPT"}`),
		line("user", `,"uuid":"cu3","promptId":"p-new"`, `{"role":"user","content":[{"type":"text","text":"COPIED_INTERRUPT_MARKER"}]}`),
		line("user", `,"uuid":"nu1","promptId":"p-new"`, `{"role":"user","content":"NEW_PROMPT"}`),
		line("assistant", `,"uuid":"na1","requestId":"r-new"`, `{"id":"nm1","role":"assistant","model":"claude-opus-5-5","stop_reason":"end_turn","content":[{"type":"text","text":"NEW_REPLY"}],"usage":{"input_tokens":10,"output_tokens":5}}`),
		line("user", `,"uuid":"nu2","promptId":"p-next"`, `{"role":"user","content":"NEXT_PROMPT"}`),
		line("user", `,"uuid":"nu3","promptId":"p-next-2"`, `{"role":"user","content":"UNANSWERED_PROMPT"}`),
	})
	events, _ := readClaudeTestEvents(t, agents.HistoryFile{SourceSystem: "claude", SessionID: forkID, Path: path})
	var prompts, requests []string
	for _, ev := range events {
		switch ev.name {
		case "user_prompt":
			prompts = append(prompts, ev.attrs["prompt"])
		case "api_request":
			requests = append(requests, ev.attrs["request_id"])
		}
	}
	if strings.Join(prompts, ",") != "NEW_PROMPT,NEXT_PROMPT,UNANSWERED_PROMPT" {
		t.Errorf("user prompts = %v, want [NEW_PROMPT NEXT_PROMPT UNANSWERED_PROMPT]", prompts)
	}
	if strings.Join(requests, ",") != "r-new" {
		t.Errorf("api requests = %v, want [r-new]", requests)
	}
}

func TestClaudeBranchKeepsEveryNativeEntryBeforeTheFirstReply(t *testing.T) {
	t.Parallel()
	const origID = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	const forkID = "11111111-2222-3333-4444-555555555555"
	forked := `,"forkedFrom":{"sessionId":"` + origID + `","messageUuid":"m"}`
	line := func(typ, extra, body string) string {
		return `{"type":"` + typ + `","sessionId":"` + forkID + `","cwd":"/work/repo-a","timestamp":"2026-11-20T10:00:00Z"` + extra + `,"message":` + body + `}`
	}
	path := filepath.Join(t.TempDir(), forkID+".jsonl")
	writeClaudeTranscript(t, path, []string{
		line("user", `,"uuid":"cu1"`+forked, `{"role":"user","content":"COPIED_PROMPT"}`),
		line("assistant", `,"uuid":"ca1","requestId":"r-copied"`+forked, `{"id":"cm1","role":"assistant","model":"claude-opus-5-5","stop_reason":"end_turn","content":[{"type":"text","text":"COPIED_REPLY"}],"usage":{"input_tokens":1000,"output_tokens":500}}`),
		line("user", `,"uuid":"cu2"`+forked, `{"role":"user","content":"COPIED_TAIL_PROMPT"}`),
		line("user", `,"uuid":"nu0"`, `{"role":"user","content":"NATIVE_FIRST_PROMPT"}`),
		line("user", `,"uuid":"nu1"`, `{"role":"user","content":"<local-command-stdout>NATIVE_COMMAND</local-command-stdout>"}`),
		line("user", `,"uuid":"nu2"`, `{"role":"user","content":"NATIVE_QUESTION"}`),
		line("assistant", `,"uuid":"na1","requestId":"r-new"`, `{"id":"nm1","role":"assistant","model":"claude-opus-5-5","stop_reason":"end_turn","content":[{"type":"text","text":"NEW_REPLY"}],"usage":{"input_tokens":10,"output_tokens":5}}`),
	})
	events, _ := readClaudeTestEvents(t, agents.HistoryFile{SourceSystem: "claude", SessionID: forkID, Path: path})
	var prompts []string
	for _, ev := range events {
		if ev.name == "user_prompt" {
			prompts = append(prompts, ev.attrs["prompt"])
		}
	}
	if strings.Join(prompts, ",") != "NATIVE_FIRST_PROMPT,NATIVE_QUESTION" {
		t.Errorf("user prompts = %v, want both native entries and no copied prompt", prompts)
	}
}
