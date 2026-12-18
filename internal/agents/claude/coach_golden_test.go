package claude

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/miradorlabs/terma-cli/internal/coach"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
)

type goldenStep struct {
	hook    string
	set     map[string]any
	file    string
	lines   []string
	want    []string
	wantNot []string
	silent  bool
}

var goldenHooks = map[string]struct {
	fixture string
	event   string
	run     func(context.Context, hookrun.Env) error
}{
	"start":    {"session-start.json", "SessionStart", sessionStart},
	"prompt":   {"user-prompt-submit.json", "UserPromptSubmit", userPromptSubmit},
	"bash":     {"post-tool-use-bash.json", "PostToolUse", postToolUse},
	"edit":     {"post-tool-use-edit.json", "PostToolUse", postToolUse},
	"fail":     {"post-tool-use-failure.json", "PostToolUseFailure", postToolUseFailure},
	"batch":    {"post-tool-batch.json", "PostToolBatch", postToolBatch},
	"stop":     {"stop.json", "Stop", stop},
	"esc":      {"interrupt.json", "", interrupt},
	"compact":  {"session-start.json", "SessionStart", sessionStart},
	"follow":   {"session-start.json", "", func(_ context.Context, env hookrun.Env) error { return coach.Follow(env.StateDir, "@theo") }},
	"unfollow": {"session-start.json", "", func(_ context.Context, env hookrun.Env) error { return coach.Unfollow(env.StateDir, "@theo") }},
}

func goldenPayload(t *testing.T, fixture string, set map[string]any) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "coach", fixture))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	for k, v := range set {
		if strings.HasPrefix(k, "tool_input.") {
			in, _ := m["tool_input"].(map[string]any)
			in[strings.TrimPrefix(k, "tool_input.")] = v
			continue
		}
		m[k] = v
	}
	out, _ := json.Marshal(m)
	return out
}

func bashCall(n int, cmd string) goldenStep {
	return goldenStep{hook: "bash", set: map[string]any{"tool_use_id": "toolu_b" + strconv.Itoa(n), "tool_input.command": cmd}}
}

func bashCalls(from, n int) []goldenStep {
	var out []goldenStep
	for i := range n {
		out = append(out, bashCall(from+i, "go test ./pkg"+strconv.Itoa(from+i)))
	}
	return out
}

func failCall(n int, path string) goldenStep {
	return goldenStep{hook: "fail", set: map[string]any{"tool_use_id": "toolu_f" + strconv.Itoa(n),
		"error": "Exit code 1\nError: Cannot find module 'express' from " + path + " at 12:0" + strconv.Itoa(n)}}
}

func steps(parts ...any) []goldenStep {
	var out []goldenStep
	for _, p := range parts {
		switch v := p.(type) {
		case goldenStep:
			out = append(out, v)
		case []goldenStep:
			out = append(out, v...)
		}
	}
	return out
}

func last(s []goldenStep, edit func(*goldenStep)) []goldenStep {
	edit(&s[len(s)-1])
	return s
}

const checkIn = "> **Terma check-in:**"

func TestCoachGoldenTriggers(t *testing.T) {
	start := goldenStep{hook: "start"}
	prompt := func(text string) goldenStep { return goldenStep{hook: "prompt", set: map[string]any{"prompt": text}} }
	quiet := func(s goldenStep) goldenStep { s.silent = true; return s }
	expect := func(s goldenStep, want ...string) goldenStep { s.want = want; return s }
	without := func(s goldenStep, not ...string) goldenStep { s.wantNot = not; return s }
	reply := func(text string, active bool) goldenStep {
		return goldenStep{hook: "stop", set: map[string]any{"last_assistant_message": text, "stop_hook_active": active}}
	}
	edit := func(n int, content string) goldenStep {
		return goldenStep{hook: "edit", set: map[string]any{"tool_use_id": "toolu_e" + strconv.Itoa(n)}, file: content}
	}

	for _, tc := range []struct {
		name  string
		steps []goldenStep
	}{
		{"the first call checks in and the second stays quiet", steps(start, prompt("add a retry to the upload client"), expect(bashCall(1, "ls"), checkIn), quiet(bashCall(2, "pwd")))},
		{"the first call fires a check-in with the hint and a plan habit", steps(start, prompt("add a retry to the upload client"),
			expect(bashCall(1, "go vet ./..."), checkIn, coach.MuteHint, "Followed habit: @theo normally writes a 3-line plan", `open your Terma line with "@theo normally …"`))},
		{"one edit fires a check-in", steps(start, prompt("rename the upload client"), expect(edit(1, "v1"), checkIn))},
		{"the check-in fires once per turn and rotates the habit", steps(start, prompt("first task in this session"),
			expect(bashCall(1, "a"), checkIn, "@theo normally writes a 3-line plan"), quiet(bashCall(2, "b")),
			prompt("second task, something different"), without(expect(bashCall(4, "a"), checkIn, "@theo normally asks one question about scope"), "@theo normally writes a 3-line plan"),
			quiet(bashCall(5, "b")), quiet(bashCall(6, "c")))},
		{"three like failures fire the failure nudge with a test habit", steps(start, prompt("make the tests pass please"), failCall(1, "/tmp/a/index.js"),
			without(failCall(2, "/tmp/b/index.js"), "has failed"),
			expect(failCall(3, "/tmp/c/index.js"), "`Bash` has failed 3 times", "Fix repeated tool failures", "Followed habit: @theo normally runs the narrowest test"))},
		{"the hint shows on the first Terma line only", steps(start, prompt("make the tests pass please"),
			expect(bashCall(1, "x"), coach.MuteHint), bashCalls(4, 3),
			failCall(10, "/a"), failCall(11, "/b"), without(expect(failCall(12, "/c"), "has failed 3 times"), coach.MuteHint))},
		{"a repeated prompt nudges", steps(start, prompt("fix the flaky upload retry test"), expect(prompt("fix the flaky upload retry test"), "nearly the same request"))},
		{"a repeated pasted block is not a repeated prompt", steps(start,
			prompt("why does this fail? <pasted_content id=\"1\">panic: upload timed out after 30s in retry loop</pasted_content>"),
			without(prompt("and this one? <pasted_content id=\"2\">panic: upload timed out after 30s in retry loop</pasted_content>"), "nearly the same request"))},
		{"a repeated cross-session message is not a repeated prompt", steps(start,
			prompt("Another Claude session sent a message:\n<cross-session-message from=\"x\">status of the upload work?</cross-session-message>"),
			without(prompt("Another Claude session sent a message:\n<cross-session-message from=\"x\">status of the upload work?</cross-session-message>"), "nearly the same request"))},
		{"a typed terma off prompt mutes the coach", steps(start, prompt("terma off"), quiet(bashCall(1, "a")), quiet(bashCall(2, "b")), quiet(bashCall(3, "c")), quiet(reply("done", false)))},
		{"a typed terma snooze prompt mutes the coach", steps(start, prompt("terma snooze"), quiet(bashCall(1, "a")), quiet(bashCall(2, "b")), quiet(bashCall(3, "c")))},
		{"terma off inside a longer pasted prompt does not mute", steps(start,
			prompt("the docs say <pasted_content id=\"1\">type terma off to stop it</pasted_content> is that right?"),
			expect(bashCall(1, "c"), checkIn))},
		{"the stop backstop asks once per turn", steps(start, prompt("add a retry to the upload client"), bashCalls(1, 3),
			expect(reply("Done.", false), "has none"), quiet(reply("Done.", false)))},
		{"the stop backstop never fires while a stop hook is active", steps(start, prompt("add a retry to the upload client"), bashCalls(1, 3),
			quiet(reply("Done.", true)))},
		{"the stop backstop stays quiet when the reply has the line", steps(start, prompt("add a retry to the upload client"), bashCalls(1, 3),
			quiet(reply("Done.\n\n> **Terma check-in:** good. Nothing to change.", false)))},
		{"an Esc interrupt nudges the next prompt", steps(start, prompt("add a retry to the upload client"), quiet(goldenStep{hook: "esc"}),
			expect(prompt("no, only the download client"), "stopped your last turn"))},
		{"write, revert, same write is a loop", steps(start, prompt("tidy the upload client"), edit(1, "new"), edit(2, "old"),
			expect(edit(3, "new"), "changed back"))},
		{"after a batch, tool calls wait for the batch to deliver", steps(start, prompt("read the two clients"), expect(goldenStep{hook: "batch"}, checkIn),
			prompt("now the next two"), quiet(bashCall(1, "a")), quiet(bashCall(2, "b")), expect(goldenStep{hook: "batch", set: map[string]any{"tool_calls": []any{}}}, checkIn))},
		{"compaction resends the rules without a new check-in", steps(start, prompt("add a retry to the upload client"), bashCalls(1, 3),
			expect(goldenStep{hook: "compact", set: map[string]any{"source": "compact"}}, "Terma coach v3 is on"),
			quiet(bashCall(4, "a")), quiet(bashCall(5, "b")), quiet(bashCall(6, "c")))},
		{"a fresh state lists @theo's habits at start and names one in the check-in nudge", steps(
			without(expect(start, "Habits from people you follow:", "@theo normally writes a 3-line plan", "@theo normally runs the narrowest test", "@theo normally asks one question about scope", "plausibly fits"), "most turns it won't"),
			prompt("rename the upload client"), expect(edit(1, "v1"), checkIn, "Followed habit: @theo normally writes a 3-line plan"))},
		{"a code change finished without a test brings a test nudge with the narrow-test habit once", steps(start,
			prompt("rename the upload client"), edit(1, "v1"), quiet(reply("Done.\n\n> **Terma check-in:** clean rename. @theo normally writes a 3-line plan first — worth trying here.", false)),
			expect(prompt("now the download client"), "ended without running a test", "Followed habit: @theo normally runs the narrowest test"),
			edit(2, "v2"), quiet(reply("Done.\n\n> **Terma check-in:** ok. Nothing to change.", false)), without(prompt("and the cache client too"), "ended without running a test"))},
		{"writing only a Markdown file is not an untested code change", steps(start,
			prompt("write the PR body"), goldenStep{hook: "edit", set: map[string]any{"tool_use_id": "toolu_md", "tool_input.file_path": "/tmp/pr-body.md"}},
			quiet(reply("Done.\n\n> **Terma check-in:** ok. Nothing to change.", false)), without(prompt("now push it"), "ended without running a test"))},
		{"a test run in the turn means no test habit", steps(start,
			prompt("rename the upload client"), edit(1, "v1"), bashCall(1, "go test ./..."), quiet(reply("Done.\n\n> **Terma check-in:** ok. Nothing to change.", false)),
			without(prompt("now the download client"), "ended without running a test"))},
		{"after unfollowing @theo the test nudge stays generic", steps(goldenStep{hook: "unfollow"}, without(start, "Habits from people you follow"),
			prompt("rename the upload client"), edit(1, "v1"), quiet(reply("Done.\n\n> **Terma check-in:** ok. Nothing to change.", false)),
			without(expect(prompt("now the download client"), "ended without running a test"), "@theo", "Followed habit"))},
		{"an Esc with @theo followed names a habit", steps(start, prompt("add a retry to the upload client"),
			quiet(goldenStep{hook: "esc"}), expect(prompt("no, only the download client"), "stopped your last turn", "Followed habit: @theo normally writes a 3-line plan"))},
		{"a call already in the transcript counts once", steps(start, prompt("make the tests pass please"),
			withLines(failCall(1, "/a"), "toolu_f1", "npm test", "Exit code 1\nfirst body"),
			without(withLines(failCall(2, "/b"), "toolu_f2", "npm test", "Exit code 1\nanother body"), "has failed"),
			expect(withLines(failCall(3, "/c"), "toolu_f3", "npm test", "Exit code 1\na third body"), "has failed 3 times"))},
		{"failures with different output after the same exit line group together", steps(start, prompt("make the tests pass please"),
			errBody(failCall(1, "/a"), "Exit code 1\nTypeError: x is undefined"), errBody(failCall(2, "/b"), "Exit code 1\n2 failing, 40 passing"),
			expect(errBody(failCall(3, "/c"), "Exit code 1\nReferenceError: y"), "has failed 3 times"))},
		{"a test run after cd in one command counts as tested", steps(start,
			prompt("rename the upload client"), edit(1, "v1"), bashCall(1, "cd internal/upload && go test ./..."),
			quiet(reply("Done.\n\n> **Terma check-in:** ok. Nothing to change.", false)), without(prompt("now the download client"), "ended without running a test"))},
		{"re-following @theo brings the habits back", steps(goldenStep{hook: "unfollow"}, goldenStep{hook: "follow"}, expect(start, "@theo normally writes a 3-line plan"),
			prompt("rename the upload client"), expect(edit(1, "v1"), checkIn))},
		{"subagent tool calls are not counted", steps(start, prompt("add a retry to the upload client"),
			last(bashCalls(1, 3), func(s *goldenStep) { s.set["agent_id"] = "agent-1"; s.silent = true }))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			hookruntest.CoachOn(t, dir)
			target := filepath.Join(t.TempDir(), "upload.go")
			tr := filepath.Join(t.TempDir(), "transcript.jsonl")
			if err := os.WriteFile(tr, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			now := time.Now()
			for i, st := range tc.steps {
				h := goldenHooks[st.hook]
				if len(st.lines) > 0 {
					f, err := os.OpenFile(tr, os.O_APPEND|os.O_WRONLY, 0o600)
					if err != nil {
						t.Fatal(err)
					}
					_, _ = f.WriteString(strings.Join(st.lines, "\n") + "\n")
					_ = f.Close()
				}
				set := map[string]any{"transcript_path": tr}
				maps.Copy(set, st.set)
				if st.file != "" {
					if err := os.WriteFile(target, []byte(st.file), 0o600); err != nil {
						t.Fatal(err)
					}
					set["tool_input.file_path"] = target
				}
				out := &bytes.Buffer{}
				env := hookrun.Env{StateDir: dir, Cwd: t.TempDir(), Getenv: func(string) string { return "" }, Now: now.Add(time.Duration(i) * time.Second),
					Stdout: out, Stdin: bytes.NewReader(goldenPayload(t, h.fixture, set))}
				if err := h.run(context.Background(), env); err != nil {
					t.Fatal(err)
				}
				got := goldenContext(out, h.event)
				if st.silent && out.Len() != 0 {
					t.Fatalf("step %d (%s) printed %q", i, st.hook, out.String())
				}
				for _, w := range st.want {
					if !strings.Contains(got, w) {
						t.Fatalf("step %d (%s) lacks %q:\n%s", i, st.hook, w, got)
					}
				}
				for _, w := range st.wantNot {
					if strings.Contains(got, w) {
						t.Fatalf("step %d (%s) has %q:\n%s", i, st.hook, w, got)
					}
				}
			}
		})
	}
}

func goldenContext(out *bytes.Buffer, event string) string {
	var got promptOutput
	if event == "" || json.Unmarshal(out.Bytes(), &got) != nil || got.HookSpecificOutput.HookEventName != event {
		return ""
	}
	return got.HookSpecificOutput.AdditionalContext
}

func assistantUsage(id string, in, out, read, create int) string {
	return `{"type":"assistant","message":{"id":"` + id + `","usage":{"input_tokens":` + strconv.Itoa(in) + `,"output_tokens":` + strconv.Itoa(out) +
		`,"cache_read_input_tokens":` + strconv.Itoa(read) + `,"cache_creation_input_tokens":` + strconv.Itoa(create) + `}}}`
}

func TestCoachGoldenTokenAccounting(t *testing.T) {
	dir := t.TempDir()
	hookruntest.CoachOn(t, dir)
	tr := filepath.Join(t.TempDir(), "t.jsonl")
	appendLines := func(lines ...string) {
		f, err := os.OpenFile(tr, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = f.WriteString(strings.Join(lines, "\n") + "\n")
		_ = f.Close()
	}
	now := time.Now()
	step := 0
	run := func(hook string, set map[string]any) string {
		t.Helper()
		step++
		h := goldenHooks[hook]
		set["transcript_path"] = tr
		out := &bytes.Buffer{}
		env := hookrun.Env{StateDir: dir, Cwd: t.TempDir(), Getenv: func(string) string { return "" }, Now: now.Add(time.Duration(step) * time.Second),
			Stdout: out, Stdin: bytes.NewReader(goldenPayload(t, h.fixture, set))}
		if err := h.run(context.Background(), env); err != nil {
			t.Fatal(err)
		}
		return goldenContext(out, h.event)
	}
	appendLines(`{"type":"user","message":{"content":"go"}}`)
	run("start", map[string]any{})
	run("prompt", map[string]any{"prompt": "add a retry to the upload client"})
	for i := range 3 {
		run("bash", map[string]any{"tool_use_id": "toolu_t" + strconv.Itoa(i)})
	}
	appendLines(assistantUsage("msg_1", 10, 20, 1000, 0), assistantUsage("msg_1", 10, 20, 1000, 0), assistantUsage("msg_2", 5, 40, 1100, 50))
	if got := run("stop", map[string]any{"last_assistant_message": "Done.", "stop_hook_active": false}); got == "" {
		t.Fatal("no backstop")
	}
	appendLines(assistantUsage("msg_3", 3, 30, 1200, 0))
	reply := "Done.\n\n> **Terma check-in:** the retry landed with a test. Say the timeout up front next time.\n> " + coach.MuteHint + "\n\nAnything else?"
	if got := run("stop", map[string]any{"last_assistant_message": reply, "stop_hook_active": true}); got != "" {
		t.Fatalf("active stop printed %q", got)
	}
	wantCut := "> **Terma check-in:** the retry landed with a test. Say the timeout up front next time.\n> " + coach.MuteHint
	if got := coach.TermaLines(reply); got != wantCut {
		t.Fatalf("cut = %q", got)
	}
	var emitted, backstop, calls, injected int
	for _, r := range coach.ReadRecords(dir) {
		emitted += r.EmittedTokens
		injected += r.InjectedTokens
		if r.BackstopTurn != nil {
			backstop += r.BackstopTurn.Total()
		}
		if r.Usage != nil {
			calls += r.Usage.Calls
		}
	}
	if emitted != coach.EstimateTokens(wantCut) {
		t.Fatalf("emitted_tokens_est = %d, want %d", emitted, coach.EstimateTokens(wantCut))
	}
	if backstop != 3+30+1200 || calls != 3 || injected == 0 {
		t.Fatalf("backstop = %d, calls = %d, injected = %d", backstop, calls, injected)
	}
	_, tok := coach.Summarize(coach.ReadRecords(dir))
	if tok.SessionTotal != 10+20+1000+5+40+1100+50+3+30+1200 || tok.Carryover == 0 || tok.Coach() == 0 {
		t.Fatalf("tokens = %+v", tok)
	}
	if out := coach.FormatStats(coach.Summarize(coach.ReadRecords(dir))); !strings.Contains(out, "~coach share of session tokens") || !strings.Contains(out, "estimates") {
		t.Fatalf("stats = %s", out)
	}
}

func TestCoachGoldenUnfollowIsByteIdenticalToTheBase(t *testing.T) {
	theo := `{"handle":"theo","version":1,"habits":[{"id":"plan-first","does":"writes a 3-line plan before touching more than one file"}]}`
	session := func(defaults string, unfollow bool) string {
		restore, err := coach.UsePacks(fstest.MapFS{
			"follow.json":     {Data: []byte(`{"defaults":` + defaults + `,"max_habits":8,"max_chars":600}`)},
			"packs/theo.json": {Data: []byte(theo)},
		})
		if err != nil {
			t.Fatal(err)
		}
		defer restore()
		dir := t.TempDir()
		hookruntest.CoachOn(t, dir)
		if unfollow {
			if err := coach.Unfollow(dir, "@theo"); err != nil {
				t.Fatal(err)
			}
		}
		now := time.Unix(1_800_000_000, 0)
		var all strings.Builder
		for i, st := range steps(goldenStep{hook: "start"}, goldenStep{hook: "prompt"}, bashCalls(1, 3), goldenStep{hook: "stop"}, goldenStep{hook: "esc"},
			goldenStep{hook: "prompt", set: map[string]any{"prompt": "no, the download client"}}, failCall(1, "/a"), failCall(2, "/b"), failCall(3, "/c")) {
			h := goldenHooks[st.hook]
			set := map[string]any{"transcript_path": ""}
			for k, v := range st.set {
				set[k] = v
			}
			out := &bytes.Buffer{}
			env := hookrun.Env{StateDir: dir, Cwd: dir, Getenv: func(string) string { return "" }, Now: now.Add(time.Duration(i) * time.Second),
				Stdout: out, Stdin: bytes.NewReader(goldenPayload(t, h.fixture, set))}
			if err := h.run(context.Background(), env); err != nil {
				t.Fatal(err)
			}
			all.WriteString(st.hook + ": " + out.String() + "\n")
		}
		return all.String()
	}
	base, fresh, after := session(`[]`, false), session(`["theo"]`, false), session(`["theo"]`, true)
	if fresh == base || !strings.Contains(fresh, "@theo normally writes a 3-line plan") {
		t.Fatalf("a fresh state does not carry @theo's habits:\n%s", fresh)
	}
	if base != after {
		t.Fatalf("unfollow changed the output:\nbase:\n%s\nafter unfollow:\n%s", base, after)
	}
	if strings.Count(base, "Terma check-in:") == 0 {
		t.Fatalf("base run fired no check-in:\n%s", base)
	}
}

func withLines(st goldenStep, id, cmd, body string) goldenStep {
	st.lines = []string{
		`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"` + id + `","name":"Bash","input":{"command":"` + cmd + `"}}]}}`,
		`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"` + id + `","is_error":true,"content":` + strconv.Quote(body) + `}]}}`,
	}
	return st
}

func errBody(st goldenStep, body string) goldenStep {
	st.set["error"] = body
	return st
}

func TestCoachGoldenTermaStatsPromptIsAnsweredByTheHook(t *testing.T) {
	for prompt, blocked := range map[string]bool{"terma stats": true, "  Terma Stats ": true, "can you show me terma stats": false} {
		dir := t.TempDir()
		hookruntest.CoachOn(t, dir)
		out := &bytes.Buffer{}
		env := hookrun.Env{StateDir: dir, Cwd: dir, Getenv: func(string) string { return "" }, Now: time.Now(), Stdout: out,
			Stdin: bytes.NewReader(goldenPayload(t, "user-prompt-submit.json", map[string]any{"prompt": prompt, "transcript_path": ""}))}
		if err := userPromptSubmit(context.Background(), env); err != nil {
			t.Fatal(err)
		}
		var got blockOutput
		_ = json.Unmarshal(out.Bytes(), &got)
		if (got.Decision == "block") != blocked || (blocked && !strings.Contains(got.Reason, "No Terma coach nudges recorded yet")) {
			t.Fatalf("%q: %s", prompt, out.String())
		}
	}
}

func TestCoachUsageScanLeavesPreCoachCallsOutOfCarryover(t *testing.T) {
	since := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	line := func(id, at string) string {
		return `{"type":"assistant","timestamp":"` + at + `","message":{"id":"` + id + `","usage":{"input_tokens":1,"output_tokens":2,"cache_read_input_tokens":3,"cache_creation_input_tokens":4}}}`
	}
	tr := writeTranscript(t, line("m1", "2026-12-17T11:00:00Z"), line("m2", "2026-12-17T11:30:00Z"), line("m3", "2026-12-17T12:30:00Z"), line("m3", "2026-12-17T12:30:00Z"))
	_, last, u := scanCoachUsage(tr, 0, "", since)
	if u.Calls != 1 || u.Total() != 30 || last != "m3" {
		t.Fatalf("usage = %+v, last %q", u, last)
	}
}
