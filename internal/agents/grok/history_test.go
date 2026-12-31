package grok

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

const (
	sessA   = "01a20a89-78f7-78d3-a723-6fbb4e3046b7"
	sessB   = "01a20a89-b74c-7331-a24d-629602e75485"
	sessC   = "01a20a8a-0000-7000-8000-000000000003"
	sessD   = "01a20a8a-0000-7000-8000-000000000004"
	sessE   = "01a20a8a-0000-7000-8000-000000000005"
	prompt1 = "f2840af0-0251-4173-83ad-3d500b99e591"
	prompt2 = "f2840af0-0251-4173-83ad-3d500b99e592"
	prompt3 = "f2840af0-0251-4173-83ad-3d500b99e593"
)

func TestGrokHistoryReplaysATurnLikeLiveGrok(t *testing.T) {
	g := newGrokRig(t)
	file := filepath.Join(g.collected, "file.txt")
	l := g.lines(sessA).
		user("SECRET-PROMPT-1 ", 0).user("continued", 0).
		tool("call-1", "read_file", map[string]any{"target_file": file}, map[string]any{"type": "ReadFile", "FileContent": map[string]any{"content": "SECRET-FILE"}}, "").
		tool("call-2", "search_replace", map[string]any{"file_path": file, "old_string": "// a", "new_string": "// b"},
			map[string]any{"type": "SearchReplace", "EditsApplied": map[string]any{"tool_output_for_prompt": "SECRET-EDIT"}}, "").
		tool("call-3", "run_terminal_command", map[string]any{"command": "sleep 3; echo bg"},
			map[string]any{"type": "BackgroundTaskStarted", "task_id": "task-1", "summary": "started"}, "").
		tool("call-4", "run_terminal_command", map[string]any{"command": "rm -rf /"}, nil, "rejected").
		tool("call-5", "read_file", map[string]any{"target_file": file}, nil, "cancelled").
		reply("SECRET-REPLY").
		done(prompt1, map[string]any{"inputTokens": 30, "outputTokens": 6, "totalTokens": 36, "cachedReadTokens": 10, "cacheCreationTokens": 0, "reasoningTokens": 2, "modelCalls": 2,
			"modelUsage": map[string]any{
				"grok-4.7-build":      map[string]any{"inputTokens": 20, "outputTokens": 4, "totalTokens": 24, "cachedReadTokens": 10, "reasoningTokens": 2, "modelCalls": 1, "costUsdTicks": 654485000, "apiDurationMs": 900},
				"grok-4.7-build-fast": map[string]any{"inputTokens": 10, "outputTokens": 2, "totalTokens": 12, "modelCalls": 1, "costUsdTicks": 4999},
			}}).
		synthetic("SYNTHETIC").reply("second").
		done(prompt2, usage("grok-4.7-build", 5, 1, 10000)).
		add(map[string]any{"sessionUpdate": "compaction_checkpoint"}).
		add(map[string]any{"sessionUpdate": "auto_compact_completed", "tokens_before": 900, "tokens_after": 300})
	g.session(g.collected, sessA, nil, l.out...)
	recs := g.mustUpload(sessA)
	calls := named(recs, "grok_code.api_request")
	if len(calls) != 3 {
		t.Fatalf("api requests = %d, want 3 (two models, then one)", len(calls))
	}
	if calls[0].str("model") != "grok-4.7-build" || calls[1].str("model") != "grok-4.7-build-fast" || calls[2].str("model") != "grok-4.7" {
		t.Errorf("models = %q %q %q", calls[0].str("model"), calls[1].str("model"), calls[2].str("model"))
	}
	if calls[0].num("cost_usd_micros") != 65449 || calls[1].num("cost_usd_micros") != 0 || calls[2].num("cost_usd_micros") != 1 {
		t.Errorf("costs = %d %d %d", calls[0].num("cost_usd_micros"), calls[1].num("cost_usd_micros"), calls[2].num("cost_usd_micros"))
	}
	if calls[0].num("event.sequence") != calls[1].num("event.sequence")-1 || calls[0].str("stop_reason") != "stop" || calls[0].num("duration_ms") != 900 {
		t.Errorf("first call: seq %d/%d stop %q", calls[0].num("event.sequence"), calls[1].num("event.sequence"), calls[0].str("stop_reason"))
	}
	if calls[2].num("turn_number") != 1 || calls[2].str("prompt.id") != prompt2 {
		t.Errorf("second turn = %d %q", calls[2].num("turn_number"), calls[2].str("prompt.id"))
	}
	users := named(recs, semconv.TermaUserMessageEvent)
	if len(users) != 1 || users[0].str(semconv.TermaMessageTextKey) != "SECRET-PROMPT-1 continued" || users[0].str(semconv.TermaMessageIDKey) != prompt1 || users[0].has(semconv.GenAIAgentNameKey) {
		t.Fatalf("user messages = %+v", users)
	}
	results := named(recs, "grok_code.tool_result")
	if len(results) != 3 {
		t.Fatalf("tool results = %d, want 3", len(results))
	}
	if results[0].str("file_path") != file || results[0].str("tool_output") != "SECRET-FILE" || results[0].str("file_extension") != "txt" || results[0].has("variant") {
		t.Errorf("read_file result = %v", results[0].attrs)
	}
	if strings.Contains(results[0].str("tool_input"), "variant") {
		t.Error("tool_input kept grok's variant key")
	}
	if results[1].str("tool_input") == "" || results[1].str("tool_output") != "SECRET-EDIT" {
		t.Errorf("an edit whose old_string starts with // lost its content: %v", results[1].attrs)
	}
	if got := results[2].str("tool_output"); got != "<task-id>task-1</task-id>\nstarted" {
		t.Errorf("background start output = %q", got)
	}
	if d := named(recs, "grok_code.tool_decision"); len(d) != 1 || d[0].str("decision") != "deny" || d[0].str("source") != "user_reject" {
		t.Errorf("decisions = %+v", d)
	}
	if touched := named(recs, semconv.TermaFilesTouchedEvent); len(touched) != 1 || touched[0].str(semconv.GenAIToolCallIDKey) != "call-2" {
		t.Errorf("files touched = %+v", touched)
	}
	if c := named(recs, "grok_code.compaction"); len(c) != 1 || c[0].num("tokens_before") != 900 || c[0].num("tokens_after") != 300 {
		t.Errorf("compactions = %+v", c)
	}
	titles := named(recs, semconv.TermaSessionTitleEvent)
	if len(titles) != 1 || titles[0].str(semconv.TermaSessionTitleKey) != "TITLE-"+sessA || titles[0].at < recs[len(recs)-2].at {
		t.Errorf("titles = %+v", titles)
	}
	var last uint64
	for _, r := range recs {
		if !r.attrs[semconv.TermaSessionHistoricalKey].GetBoolValue() {
			t.Errorf("%s is not marked historical", r.name)
		}
		if r.native && r.at <= last {
			t.Errorf("%s at %d is not after %d", r.name, r.at, last)
		}
		if r.native {
			last = r.at
		}
	}
	if n, err := g.count(sessA); err != nil || n != len(recs) {
		t.Errorf("planning counted %d (%v), upload sent %d", n, err, len(recs))
	}
	again := g.mustUpload(sessA)
	for i := range recs {
		if recs[i].at != again[i].at || recs[i].num("event.sequence") != again[i].num("event.sequence") {
			t.Fatal("a second read did not replay the same records")
		}
	}
}

func TestGrokHistoryFillsCostFromUsageOnlyOnAUniqueMatch(t *testing.T) {
	for _, tc := range []struct {
		name  string
		turns int
		twin  bool
		want  int64
	}{
		{"one matching usage row", 1, false, 65449},
		{"two matching usage rows", 2, false, 0},
		{"a priced twin within two seconds", 1, true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newGrokRig(t)
			l := g.lines(sessA).user("p", 0).done(prompt1, usage("grok-4.7-build", 100, 10, nil))
			if tc.twin {
				l.user("q", 0).done(prompt2, usage("grok-4.7-build", 100, 10, 7))
			}
			dir := g.session(g.collected, sessA, nil, l.out...)
			ended := g.at.Add(2 * time.Second).Format(time.RFC3339Nano)
			row := map[string]any{"endedAt": ended, "inputTokens": 100, "outputTokens": 110 - 100, "totalTokens": 110, "cachedReadTokens": 50, "cacheCreationTokens": 0,
				"reasoningTokens": 5, "modelCalls": 1, "costUsdTicks": 654485000,
				"modelUsage": map[string]any{"grok-4.7-build": map[string]any{"inputTokens": 100, "outputTokens": 10, "totalTokens": 110, "cachedReadTokens": 50, "reasoningTokens": 5, "modelCalls": 1, "costUsdTicks": 654485000}}}
			rows := []any{row}
			if tc.turns == 2 {
				rows = append(rows, row)
			}
			g.write(filepath.Join(dir, grokUsageName), mustJSON(t, map[string]any{"turns": rows}))
			calls := named(g.mustUpload(sessA), "grok_code.api_request")
			if got := calls[0].num("cost_usd_micros"); got != tc.want || (tc.want == 0) == calls[0].has("cost_usd_micros") {
				t.Errorf("cost = %d (present %v), want %d", got, calls[0].has("cost_usd_micros"), tc.want)
			}
		})
	}
}

func TestGrokHistoryDiscovery(t *testing.T) {
	g := newGrokRig(t)
	g.session(g.collected, sessA, nil, g.lines(sessA).user("p", 0).done(prompt1, usage("m", 1, 1, 1)).out...)
	g.session(g.collected, "commands", map[string]any{"info": map[string]any{"id": "other"}}, "{}")
	g.session(g.collected, sessC, nil)
	cwdless := g.session(g.collected, sessD, map[string]any{"info": map[string]any{"id": sessD}}, g.lines(sessD).user("p", 0).out...)
	g.write(filepath.Join(filepath.Dir(cwdless), grokCwdName), g.collected)
	g.write(filepath.Join(g.sessions, "sandbox-events.jsonl"), "{}")
	g.write(filepath.Join(cwdless+".lock"), "")
	unreadable := g.session(g.none, sessB, nil, g.lines(sessB).user("p", 0).out...)
	if err := os.Chmod(filepath.Join(unreadable, grokSummaryName), 0); err != nil {
		t.Fatal(err)
	}
	files, err := Agent{}.DiscoverHistory(context.Background(), agents.HistoryDiscoverOptions{Since: g.at.Add(72 * time.Hour), Now: g.at.Add(96 * time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]agents.HistoryFile{}
	for _, f := range files {
		got[f.SessionID] = f
	}
	if len(got) != 3 {
		t.Fatalf("found %v", got)
	}
	if f := got[sessA]; !f.OutsideSince || f.CompanionReadError != "" || len(f.ExtraPaths) != 1 {
		t.Errorf("session = %+v", f)
	}
	if f := got[sessD]; len(f.ExtraPaths) != 2 || !strings.HasSuffix(f.ExtraPaths[1], grokCwdName) {
		t.Errorf("a session that relies on .cwd = %+v", f)
	}
	if runtime.GOOS != "windows" && os.Geteuid() != 0 {
		if f := got[sessB]; f.CompanionReadError == "" || !f.ModTime.IsZero() || f.OutsideSince || f.Active {
			t.Errorf("unreadable session = %+v", f)
		}
	}
	if f := got[sessA]; f.Path != filepath.Join(g.sessions, groupName(g.collected), sessA, grokUpdatesName) {
		t.Errorf("path = %s", f.Path)
	}
}

func TestGrokHistoryRefusesSymlinks(t *testing.T) {
	g := newGrokRig(t)
	orig := g.session(g.collected, sessA, nil, g.lines(sessA).user("SECRET-A", 0).done(prompt1, usage("m", 1, 1, 1)).out...)
	if err := os.Symlink(orig, filepath.Join(filepath.Dir(orig), sessB)); err != nil {
		t.Skip("no symlinks here")
	}
	leaf := g.session(g.collected, sessC, nil)
	if err := os.Symlink(filepath.Join(orig, grokUpdatesName), filepath.Join(leaf, grokUpdatesName)); err != nil {
		t.Fatal(err)
	}
	files := g.discover()
	if _, ok := files[sessB]; ok {
		t.Error("a symlinked session folder was discovered")
	}
	if _, ok := files[sessC]; ok {
		t.Error("a session whose updates.jsonl is a symlink was discovered")
	}
	f := files[sessA]
	moved := filepath.Join(g.home, "moved")
	if err := os.Rename(orig, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(moved, orig); err != nil {
		t.Fatal(err)
	}
	if err := (Agent{}).ReadHistory(context.Background(), f, agents.HistoryReadOptions{}, func(agents.HistorySegment) error { return nil }); err == nil {
		t.Error("a session folder swapped for a symlink was read")
	}
	root := filepath.Join(g.home, ".grok", "sessions")
	if err := os.Rename(root, root+"-real"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(root+"-real", root); err != nil {
		t.Fatal(err)
	}
	g.session(g.collected, sessD, nil, g.lines(sessD).user("p", 0).done(prompt1, usage("m", 1, 1, 1)).out...)
	if files := g.discover(); len(files) != 1 || files[sessD].Path == "" {
		t.Errorf("through a symlinked sessions folder: %v, want its one real session", files)
	}
	if len(g.mustUpload(sessD)) == 0 {
		t.Error("the session was found there but not read")
	}
}

func TestGrokHistoryRejectsAnOversizedLine(t *testing.T) {
	if testing.Short() {
		t.Skip("writes 32 MiB")
	}
	g := newGrokRig(t)
	big := `{"params":{"update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"` + strings.Repeat("x", grokLineMax) + `"}}}}`
	g.session(g.collected, sessA, nil, g.lines(sessA).user("p", 0).out[0], big)
	if _, err := g.upload(sessA); !errors.Is(err, errGrokLineTooLong) {
		t.Errorf("err = %v, want the line refused", err)
	}
}

func TestGrokHistoryForks(t *testing.T) {
	g := newGrokRig(t)
	parent := g.lines(sessA).user("PARENT-PROMPT", 0).reply("PARENT-REPLY").done(prompt1, usage("grok-4.7-build", 50, 5, 100))
	forkedAt := parent.at.Add(time.Second)
	fork := g.lines(sessB)
	fork.out = append(fork.out, parent.out...)
	fork.at = forkedAt.Add(time.Second)
	fork.user("FORK-PROMPT", 0).reply("FORK-REPLY").done(prompt2, usage("grok-4.7-build", 7, 1, 100))
	forkMeta := map[string]any{"parent_session_id": sessA, "forked_at": forkedAt.Format(time.RFC3339Nano)}
	g.session(g.collected, sessB, forkMeta, fork.out...)
	f := g.discover()[sessB]
	if f.ParentSessionID != sessA || !f.OneWayParent {
		t.Fatalf("fork = %+v", f)
	}
	recs := g.mustUpload(sessB)
	text := sentText(recs)
	if strings.Contains(text, "PARENT-") || !strings.Contains(text, "FORK-PROMPT") {
		t.Errorf("fork sent the parent's turn or lost its own: %s", text)
	}
	if calls := named(recs, "grok_code.api_request"); len(calls) != 1 || calls[0].num("input_tokens") != 7 || calls[0].num("turn_number") != 0 {
		t.Errorf("fork calls = %+v", calls)
	}
	if n, _ := g.count(sessB); n != len(recs) {
		t.Errorf("planning counted %d, upload sent %d", n, len(recs))
	}
	noID := strings.Replace(fork.out[len(fork.out)-1], `"eventId":"`+sessB+`-`, `"x":"`, 1)
	g.session(g.collected, sessB, forkMeta, append(fork.out[:len(fork.out)-1:len(fork.out)-1], noID)...)
	if _, err := g.upload(sessB); !errors.Is(err, errUnverifiedFork) {
		t.Errorf("a fork line without an event id gave %v", err)
	}
	g.session(g.collected, sessC, map[string]any{"parent_session_id": sessA, "forked_at": forkedAt.Format(time.RFC3339Nano)}, parent.out...)
	if recs := g.mustUpload(sessC); len(recs) != 0 {
		t.Errorf("a fork with no turn of its own sent %d records", len(recs))
	}
}
