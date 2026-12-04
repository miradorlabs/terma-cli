package antigravity

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

const (
	t3Conversation = "4f56f53a-9318-4a8a-8136-5c8bd563b2ee"
	t3Worktree     = "/home/dev/.t3/worktrees/terma-cli/t3-2c0e1164-91bdb0d41c8fe828"
	t3Provider     = "/home/dev/.t3/userdata/providers/antigravity/ac0a3dfd6dddb20962cecff6ee5fe65e19d3923be20e52c5ab52ff877f7e4c32"
)

type t3Payload struct {
	Event           string `json:"hookEventName"`
	InitialNumSteps int    `json:"initialNumSteps"`
	StepIdx         int    `json:"stepIdx"`
}

func TestAntigravityT3CodeThreadSendsItsTurns(t *testing.T) {
	t.Run("as captured", func(t *testing.T) { replayT3(t, "t3_acp_transcript.jsonl", nil) })
	t.Run("with made-up content", func(t *testing.T) {
		got := replayT3(t, "t3_acp_transcript_content.jsonl", []string{Agent{}.Name()})
		var prompts []string
		for _, e := range hookruntest.Named(got, semconv.TermaUserMessageEvent) {
			prompts = append(prompts, e.Attrs[semconv.TermaMessageIDKey].(string)+" "+e.Attrs[semconv.TermaTurnIDKey].(string)+" "+e.Attrs[semconv.TermaMessageTextKey].(string))
		}
		want := []string{
			"step-0 turn-1 [T3 Code: the agent in T3 thread \"made-up\" sent this message, not the user.]\n\nAct as a made-up sub-agent.\n\nWrite alpha to a made-up file, then change it.",
			"step-14 turn-15 [T3 Code: the agent in T3 thread \"made-up\" sent this message, not the user.]\nNow read the made-up file back.",
		}
		if strings.Join(prompts, "|") != strings.Join(want, "|") {
			t.Errorf("prompts\n got %q\nwant %q", prompts, want)
		}
		var replies []string
		for _, e := range hookruntest.Named(got, semconv.TermaAssistantMessageEvent) {
			replies = append(replies, e.Attrs[semconv.TermaMessageIDKey].(string)+" "+e.Attrs[semconv.TermaTurnIDKey].(string)+" "+e.Attrs[semconv.TermaMessageTextKey].(string))
		}
		if strings.Join(replies, "|") != "step-13 turn-1 Made-up reply at step 13.|step-21 turn-15 Made-up reply at step 21." {
			t.Errorf("replies %q", replies)
		}
		calls := map[string]time.Time{}
		for _, e := range hookruntest.Named(got, semconv.TermaToolCallEvent) {
			id := e.Attrs[semconv.GenAIToolCallIDKey].(string)
			calls[id] = e.Time
			if args, ok := e.Attrs[semconv.GenAIToolCallArgumentsKey].(map[string]any); !ok || len(args) == 0 {
				t.Errorf("%s went without its arguments: %v", id, e.Attrs)
			}
		}
		var results []string
		for _, e := range hookruntest.Named(got, semconv.TermaToolResultEvent) {
			id := e.Attrs[semconv.GenAIToolCallIDKey].(string)
			results = append(results, id)
			if text, _ := e.Attrs[semconv.GenAIToolCallResultKey].(string); !strings.HasSuffix(text, "made-up output of "+strings.Replace(id, "-", " ", 1)) {
				t.Errorf("%s's result: %q", id, text)
			}
			if at, ok := calls[id]; !ok || !e.Time.After(at) {
				t.Errorf("%s's result has no call before it", id)
			}
		}
		if s := strings.Join(results, " "); s != "step-2 step-4 step-7 step-9 step-12 step-17 step-19" {
			t.Errorf("results %s", s)
		}
	})
}

func replayT3(t *testing.T, fixture string, agents []string) []spool.Event {
	t.Helper()
	root := hookruntest.InitRepo(t)
	home := isolatedHome(t)
	provider := filepath.Join(home, ".t3", "userdata", "providers", "antigravity", filepath.Base(t3Provider))
	transcript := filepath.Join(provider, t3AppDataDir, "brain", t3Conversation, ".system_generated", "logs", antigravityTranscriptName)
	if err := os.MkdirAll(filepath.Dir(transcript), 0o700); err != nil {
		t.Fatal(err)
	}
	steps, err := os.ReadFile(filepath.Join("testdata", fixture))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.SplitAfter(string(steps), "\n")
	lines = lines[:len(lines)-1]
	data, err := os.ReadFile(filepath.Join("testdata", "t3_acp_hooks.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	moved := strings.NewReplacer(t3Worktree, hookruntest.InJSON(root), "/home/dev", hookruntest.InJSON(home)).Replace(string(data))
	var payloads []string
	var parsed []t3Payload
	sc := bufio.NewScanner(strings.NewReader(moved))
	for sc.Scan() {
		var p t3Payload
		if err := json.Unmarshal(sc.Bytes(), &p); err != nil {
			t.Fatal(err)
		}
		payloads, parsed = append(payloads, sc.Text()), append(parsed, p)
	}
	if len(payloads) != 27 {
		t.Fatalf("the capture has %d payloads, want 27", len(payloads))
	}

	upTo := func(i int) int {
		switch p := parsed[i]; p.Event {
		case "PreInvocation":
			return p.InitialNumSteps
		case "PostToolUse":
			return p.StepIdx
		}
		stopped := false
		for _, next := range parsed[i+1:] {
			if next.Event == "Stop" {
				stopped = true
			}
			if next.Event == "PreInvocation" {
				if stopped || parsed[i].Event == "Stop" {
					return next.InitialNumSteps - 1
				}
				return next.InitialNumSteps
			}
		}
		return len(lines)
	}
	handlers := map[string]func(context.Context, hookrun.Env) error{
		"PreInvocation": preInvocation, "PostToolUse": postToolUse, "PostInvocation": postInvocation, "Stop": stop,
	}
	sp, _ := hookruntest.OpenSpool(t.TempDir())
	stateDir := t.TempDir()
	hookDir := filepath.Join(provider, "config")
	for i, p := range payloads {
		if err := os.WriteFile(transcript, []byte(strings.Join(lines[:upTo(i)], "")), 0o600); err != nil {
			t.Fatal(err)
		}
		if parsed[i].Event == "PostToolUse" && parsed[i].StepIdx == 4 {
			hookruntest.WriteFile(t, root, "probe17.txt", "alpha\n")
		}
		var stdout bytes.Buffer
		env := hookrun.Env{StateDir: stateDir, Now: time.Now(), Cwd: hookDir, Policy: hookruntest.Admitting(root), Agents: agents, Stdin: strings.NewReader(p), Stdout: &stdout, Spool: sp, Version: "test"}
		if err := handlers[parsed[i].Event](context.Background(), env); err != nil {
			t.Fatal(err)
		}
		if strings.TrimSpace(stdout.String()) != "{}" {
			t.Fatalf("payload %d: agy expects {} on stdout, got %q", i, stdout.String())
		}
	}

	var tools, calls []string
	var input, output int64
	touched := 0
	spooled := hookruntest.Spooled(t, sp)
	for _, e := range spooled {
		if e.SessionID != t3Conversation {
			t.Errorf("%s for session %q", e.Name, e.SessionID)
		}
		switch e.Name {
		case semconv.TermaToolCallEvent:
			tools = append(tools, e.Attrs[semconv.GenAIToolNameKey].(string)+"/"+e.Attrs[semconv.GenAIToolCallIDKey].(string)+"/"+
				e.Attrs[semconv.TermaTurnIDKey].(string)+"/"+e.Attrs[semconv.TermaOperationStatusKey].(string))
		case semconv.TermaModelCallEvent:
			calls = append(calls, e.Attrs[semconv.TermaModelCallIDKey].(string)+"/"+e.Attrs[semconv.TermaTurnIDKey].(string))
			in, _ := norm(e.Attrs[semconv.GenAIUsageInputTokensKey]).(float64)
			out, _ := norm(e.Attrs[semconv.GenAIUsageOutputTokensKey]).(float64)
			input, output = input+int64(in), output+int64(out)
			if e.Attrs[semconv.GenAIRequestModelKey] != "gemini-4-neon-low" {
				t.Errorf("model call %v", e.Attrs)
			}
		case semconv.TermaFilesTouchedEvent:
			touched++
			if hookruntest.Joined(e.Attrs[semconv.TermaFilesPathsKey]) != "probe17.txt" {
				t.Errorf("files touched: %v", e.Attrs)
			}
		}
	}
	wantTools := []string{
		"read_file/step-2/turn-1/completed", "write_file/step-4/turn-1/completed", "edit_file/step-7/turn-1/completed",
		"run_command/step-9/turn-1/completed", "read_file/step-12/turn-1/error",
		"run_command/step-17/turn-15/completed", "run_command/step-19/turn-15/completed",
	}
	if strings.Join(tools, " ") != strings.Join(wantTools, " ") {
		t.Errorf("tool calls\n got %v\nwant %v", tools, wantTools)
	}
	wantCalls := []string{
		"step-1/turn-1", "step-3/turn-1", "step-6/turn-1", "step-8/turn-1", "step-11/turn-1", "step-13/turn-1",
		"step-16/turn-15", "step-18/turn-15", "step-21/turn-15",
	}
	if strings.Join(calls, " ") != strings.Join(wantCalls, " ") {
		t.Errorf("model calls\n got %v\nwant %v", calls, wantCalls)
	}
	var wantIn, wantOut int64
	for _, l := range lines {
		var s struct{ InputTokens, CacheReadTokens, OutputTokens int64 }
		var raw map[string]json.RawMessage
		_ = json.Unmarshal([]byte(l), &raw)
		_ = json.Unmarshal(raw["input_tokens"], &s.InputTokens)
		_ = json.Unmarshal(raw["cache_read_tokens"], &s.CacheReadTokens)
		_ = json.Unmarshal(raw["output_tokens"], &s.OutputTokens)
		wantIn, wantOut = wantIn+s.InputTokens+s.CacheReadTokens, wantOut+s.OutputTokens
	}
	if input != wantIn || output != wantOut {
		t.Errorf("tokens in %d out %d, want %d and %d", input, output, wantIn, wantOut)
	}
	if touched == 0 {
		t.Error("the files its file tools wrote were not recorded")
	}
	return spooled
}

func TestAntigravityACPv145HooksAndTrajectoryDB(t *testing.T) {
	root := hookruntest.InitRepo(t)
	excluded := hookruntest.InitRepo(t)
	home := isolatedHome(t)
	provider := filepath.Join(home, ".t3", "userdata", "providers", "antigravity", filepath.Base(t3Provider))
	appData := filepath.Join(provider, t3AppDataDir)
	attachments := filepath.Join(home, ".t3", "userdata", "attachments")
	if err := os.MkdirAll(attachments, 0o755); err != nil {
		t.Fatal(err)
	}
	const id = "a3fa2d72-58b6-45c8-b60c-70d2e4448a0b"
	dbPath := filepath.Join(appData, "conversations", id+".db")
	transcript := filepath.Join(appData, "brain", id, ".system_generated", "logs", antigravityTranscriptName)
	if err := os.MkdirAll(filepath.Dir(transcript), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dbPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := antigravityTranscript(&antigravityHookInput{ConversationID: id, TranscriptPath: dbPath}); got != transcript {
		t.Fatalf("antigravityTranscript(db) = %q, want %q", got, transcript)
	}
	otherDB := filepath.Join(appData, "conversations", "other-session.db")
	if got := antigravityTranscript(&antigravityHookInput{ConversationID: id, TranscriptPath: otherDB}); got != "" {
		t.Fatalf("antigravityTranscript(other db) = %q, want empty", got)
	}

	workspaces := []string{
		root,
		attachments,
		filepath.Join(provider, "config", "skills"),
		filepath.Join(root, ".gemini", "skills"),
		filepath.Join(attachments, ".gemini", "skills"),
		filepath.Join(appData, "skills"),
		filepath.Join(root, ".agents", "skills"),
		filepath.Join(attachments, ".agents", "skills"),
	}
	globalPolicy := hookruntest.Admitting(root)
	globalPolicy.Mode = "global"
	globalPolicy.IncludePrompts = true
	globalPolicy.IncludeToolContent = true
	paths := newAntigravityPaths(hookrun.Env{Policy: globalPolicy}, nil)
	if !paths.workspacesCollected(root, &antigravityHookInput{ConversationID: id, TranscriptPath: dbPath, WorkspacePaths: workspaces}) {
		t.Fatal("absent ACP skills dirs withheld content")
	}
	if paths.workspacesCollected(root, &antigravityHookInput{ConversationID: id, TranscriptPath: dbPath, WorkspacePaths: []string{root, filepath.Join(root, "vendor", "removed")}}) {
		t.Fatal("non-skill absent workspace was collected")
	}
	repoPolicy := hookruntest.Admitting(root)
	if newAntigravityPaths(hookrun.Env{Policy: repoPolicy}, nil).workspacesCollected(root, &antigravityHookInput{ConversationID: id, TranscriptPath: dbPath, WorkspacePaths: []string{root, excluded}}) {
		t.Fatal("excluded checkout was collected in ACP mode")
	}

	sp, _ := hookruntest.OpenSpool(t.TempDir())
	stateDir := t.TempDir()
	flushes := 0
	run := func(h func(context.Context, hookrun.Env) error, body map[string]any) {
		t.Helper()
		body["conversationId"] = id
		body["workspacePaths"] = workspaces
		body["transcriptPath"] = dbPath
		body["artifactDirectoryPath"] = filepath.Join(provider, "artifacts")
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		var stdout bytes.Buffer
		env := hookrun.Env{
			StateDir: stateDir, Now: time.Now(), Cwd: filepath.Join(provider, "config"),
			Policy: globalPolicy, Agents: []string{Agent{}.Name()},
			Stdin: bytes.NewReader(b), Stdout: &stdout, Spool: sp, Version: "test",
			Flush: func() { flushes++ },
		}
		if err := h(context.Background(), env); err != nil {
			t.Fatal(err)
		}
		if strings.TrimSpace(stdout.String()) != "{}" {
			t.Fatalf("stdout = %q, want {}", stdout.String())
		}
	}
	writeLines := func(lines ...string) {
		t.Helper()
		if err := os.WriteFile(transcript, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	run(preInvocation, map[string]any{"invocationNum": 1, "initialNumSteps": 0})
	t1Prompt := `{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-11-28T10:00:00Z","content":"<USER_REQUEST>\nfirst prompt\n</USER_REQUEST>"}`
	t1Call1 := `{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-28T10:00:01Z","model":"gemini-4-neon","input_tokens":100,"cache_read_tokens":20,"output_tokens":15}`
	writeLines(t1Prompt, t1Call1)
	run(postToolUse, map[string]any{"stepIdx": 1, "error": ""})
	t1Call2 := `{"step_index":3,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-28T10:00:02Z","model":"gemini-4-neon","input_tokens":200,"cache_read_tokens":50,"output_tokens":30,"content":"first reply"}`
	writeLines(t1Prompt, t1Call1, t1Call2)
	run(postInvocation, map[string]any{"invocationNum": 1, "initialNumSteps": 1})
	if flushes != 1 {
		t.Fatalf("flushes after turn 1 PostInvocation = %d, want 1", flushes)
	}

	run(preInvocation, map[string]any{"invocationNum": 2, "initialNumSteps": 1})
	t2Prompt := `{"step_index":4,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-11-28T10:01:00Z","content":"<USER_REQUEST>\nsecond prompt\n</USER_REQUEST>"}`
	t2Call := `{"step_index":5,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-28T10:01:01Z","model":"gemini-4-neon","input_tokens":300,"cache_read_tokens":0,"output_tokens":25,"content":"second reply"}`
	writeLines(t1Prompt, t1Call1, t1Call2, t2Prompt, t2Call)
	run(postInvocation, map[string]any{"invocationNum": 2, "initialNumSteps": 1})
	if flushes != 2 {
		t.Fatalf("flushes after turn 2 PostInvocation = %d, want 2", flushes)
	}
	run(stop, map[string]any{"executionNum": 0, "fullyIdle": true, "terminationReason": "SESSION_END"})

	spooled := hookruntest.Spooled(t, sp)
	if starts := hookruntest.Named(spooled, semconv.TermaSessionStartEvent); len(starts) != 1 {
		t.Fatalf("session.start count = %d, want 1", len(starts))
	}
	if tools := hookruntest.Named(spooled, semconv.TermaToolCallEvent); len(tools) != 0 {
		t.Fatalf("unexpected nameless tool calls from ACP PostToolUse: %+v", tools)
	}
	var calls []string
	for _, e := range hookruntest.Named(spooled, semconv.TermaModelCallEvent) {
		calls = append(calls, e.Attrs[semconv.TermaModelCallIDKey].(string)+"/"+e.Attrs[semconv.TermaTurnIDKey].(string))
	}
	if strings.Join(calls, " ") != "step-1/turn-1 step-3/turn-1 step-5/turn-5" {
		t.Fatalf("model calls = %v", calls)
	}
	var prompts []string
	for _, e := range hookruntest.Named(spooled, semconv.TermaUserMessageEvent) {
		prompts = append(prompts, e.Attrs[semconv.TermaTurnIDKey].(string)+":"+e.Attrs[semconv.TermaMessageTextKey].(string))
	}
	if strings.Join(prompts, "|") != "turn-1:first prompt|turn-5:second prompt" {
		t.Fatalf("prompts = %v", prompts)
	}
	var replies []string
	for _, e := range hookruntest.Named(spooled, semconv.TermaAssistantMessageEvent) {
		replies = append(replies, e.Attrs[semconv.TermaTurnIDKey].(string)+":"+e.Attrs[semconv.TermaMessageTextKey].(string))
	}
	if strings.Join(replies, "|") != "turn-1:first reply|turn-5:second reply" {
		t.Fatalf("replies = %v", replies)
	}
}

func TestAntigravityACPv145PostToolUseOmittingToolCall(t *testing.T) {
	root := hookruntest.InitRepo(t)
	home := isolatedHome(t)
	provider := filepath.Join(home, ".t3", "userdata", "providers", "antigravity", filepath.Base(t3Provider))
	appData := filepath.Join(provider, t3AppDataDir)
	const id = "b4fa2d72-58b6-45c8-b60c-70d2e4448a0c"
	dbPath := filepath.Join(appData, "conversations", id+".db")
	transcript := filepath.Join(appData, "brain", id, ".system_generated", "logs", antigravityTranscriptName)
	if err := os.MkdirAll(filepath.Dir(transcript), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dbPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	edited := filepath.Join(root, "edited.go")
	failedFile := filepath.Join(root, "failed.go")
	hookruntest.WriteFile(t, root, "edited.go", "package main\n")

	globalPolicy := hookruntest.Admitting(root)
	globalPolicy.Mode = "global"
	globalPolicy.IncludePrompts = true
	globalPolicy.IncludeToolContent = true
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
			Policy: globalPolicy, Agents: []string{Agent{}.Name()},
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
	t1Prompt := `{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-11-28T10:00:00Z","content":"edit file"}`
	t1Edit := `{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-28T10:00:01Z","model":"gemini-4-neon","input_tokens":50,"output_tokens":10,"tool_calls":[{"name":"replace_file_content","args":{"TargetFile":` + `"` + hookruntest.InJSON(edited) + `"` + `,"ReplacementContent":"package main\nfunc ok() {}\n"}}]}`
	t1ActionOK := `{"step_index":2,"source":"SYSTEM","type":"CODE_ACTION","status":"DONE","created_at":"2026-11-28T10:00:02Z"}`
	writeLines(t1Prompt, t1Edit, t1ActionOK)
	run(postToolUse, map[string]any{"stepIdx": 1, "error": ""})

	t1FailCall := `{"step_index":3,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-28T10:00:03Z","model":"gemini-4-neon","input_tokens":60,"output_tokens":12,"tool_calls":[{"name":"write_to_file","args":{"TargetFile":` + `"` + hookruntest.InJSON(failedFile) + `"` + `,"CodeContent":"package main\n"}}]}`
	t1ActionErr := `{"step_index":4,"source":"SYSTEM","type":"CODE_ACTION","status":"ERROR","created_at":"2026-11-28T10:00:04Z","error":"permission denied"}`
	writeLines(t1Prompt, t1Edit, t1ActionOK, t1FailCall, t1ActionErr)
	run(postToolUse, map[string]any{"stepIdx": 2, "error": "permission denied"})
	run(postInvocation, map[string]any{"invocationNum": 1, "initialNumSteps": 2})

	spooled := hookruntest.Spooled(t, sp)
	tools := hookruntest.Named(spooled, semconv.TermaToolCallEvent)
	if len(tools) != 2 {
		t.Fatalf("tool calls = %d, want 2: %+v", len(tools), tools)
	}
	if tools[0].Attrs[semconv.GenAIToolNameKey] != "replace_file_content" ||
		tools[0].Attrs[semconv.GenAIToolCallIDKey] != "step-2" ||
		tools[0].Attrs[semconv.TermaTurnIDKey] != "turn-1" ||
		tools[0].Attrs[semconv.TermaOperationStatusKey] != "completed" {
		t.Fatalf("tool[0] = %+v", tools[0].Attrs)
	}
	if args, ok := tools[0].Attrs[semconv.GenAIToolCallArgumentsKey].(map[string]any); !ok || args["TargetFile"] != edited {
		t.Fatalf("tool[0] args = %#v, want TargetFile %q", tools[0].Attrs[semconv.GenAIToolCallArgumentsKey], edited)
	}
	if tools[1].Attrs[semconv.GenAIToolNameKey] != "write_to_file" ||
		tools[1].Attrs[semconv.GenAIToolCallIDKey] != "step-4" ||
		tools[1].Attrs[semconv.TermaTurnIDKey] != "turn-1" ||
		tools[1].Attrs[semconv.TermaOperationStatusKey] != "error" {
		t.Fatalf("tool[1] = %+v", tools[1].Attrs)
	}
	touched := hookruntest.Named(spooled, semconv.TermaFilesTouchedEvent)
	if len(touched) != 1 {
		t.Fatalf("files touched = %d, want 1: %+v", len(touched), touched)
	}
	if hookruntest.Joined(touched[0].Attrs[semconv.TermaFilesPathsKey]) != "edited.go" {
		t.Fatalf("touched paths = %v, want edited.go", touched[0].Attrs[semconv.TermaFilesPathsKey])
	}
	if touched[0].Attrs[semconv.GenAIToolNameKey] != "replace_file_content" ||
		touched[0].Attrs[semconv.GenAIToolCallIDKey] != "step-2" ||
		touched[0].Attrs[semconv.TermaTurnIDKey] != "turn-1" {
		t.Fatalf("touched attrs = %+v", touched[0].Attrs)
	}
}

func TestAntigravityACPResumeAndHistoryTurnParity(t *testing.T) {
	root := hookruntest.InitRepo(t)
	home := isolatedHome(t)
	provider := filepath.Join(home, ".t3", "userdata", "providers", "antigravity", filepath.Base(t3Provider))
	appData := filepath.Join(provider, t3AppDataDir)
	const id = "c5fa2d72-58b6-45c8-b60c-70d2e4448a0d"
	dbPath := filepath.Join(appData, "conversations", id+".db")
	transcript := filepath.Join(appData, "brain", id, ".system_generated", "logs", antigravityTranscriptName)
	if err := os.MkdirAll(filepath.Dir(transcript), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dbPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	globalPolicy := hookruntest.Admitting(root)
	globalPolicy.Mode = "global"
	globalPolicy.IncludePrompts = true
	globalPolicy.IncludeToolContent = true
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
			Policy: globalPolicy, Agents: []string{Agent{}.Name()},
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

	t1Prompt := `{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-11-28T10:00:00Z","content":"turn one"}`
	t1Call := `{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-28T10:00:01Z","model":"gemini-4-neon","input_tokens":10,"output_tokens":5,"content":"reply one"}`
	t2Prompt := `{"step_index":4,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-11-28T10:01:00Z","content":"turn two"}`
	t2Call := `{"step_index":5,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-28T10:01:01Z","model":"gemini-4-neon","input_tokens":20,"output_tokens":8,"content":"reply two"}`
	t3System := `{"step_index":6,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","created_at":"2026-11-28T10:02:00Z","content":"resumed"}`
	t3Prompt := `{"step_index":7,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-11-28T10:02:01Z","content":"turn three after resume"}`
	t3Call := `{"step_index":8,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-28T10:02:02Z","model":"gemini-4-neon","input_tokens":30,"output_tokens":12,"content":"reply three"}`

	run(preInvocation, map[string]any{"invocationNum": 1, "initialNumSteps": 0})
	writeLines(t1Prompt, t1Call)
	run(postInvocation, map[string]any{"invocationNum": 1, "initialNumSteps": 0})

	run(preInvocation, map[string]any{"invocationNum": 2, "initialNumSteps": 1})
	writeLines(t1Prompt, t1Call, t2Prompt, t2Call)
	run(postInvocation, map[string]any{"invocationNum": 2, "initialNumSteps": 1})

	run(preInvocation, map[string]any{"invocationNum": 1, "initialNumSteps": 0})
	writeLines(t1Prompt, t1Call, t2Prompt, t2Call, t3System, t3Prompt, t3Call)
	run(postInvocation, map[string]any{"invocationNum": 1, "initialNumSteps": 0})

	live := hookruntest.Spooled(t, sp)
	if starts := hookruntest.Named(live, semconv.TermaSessionStartEvent); len(starts) != 1 {
		t.Fatalf("session.start count across resume = %d, want 1", len(starts))
	}
	var replayed []spool.Event
	r := &antigravityReplay{id: id, out: func(e spool.Event) error {
		replayed = append(replayed, e)
		return nil
	}}
	if err := replayAntigravity(context.Background(), transcript, r, nil); err != nil {
		t.Fatal(err)
	}
	turnsOf := func(events []spool.Event, name, idKey string) []string {
		var out []string
		for _, e := range hookruntest.Named(events, name) {
			out = append(out, e.Attrs[idKey].(string)+"/"+e.Attrs[semconv.TermaTurnIDKey].(string))
		}
		return out
	}
	wantPrompts := "step-0/turn-1 step-4/turn-5 step-7/turn-8"
	if got := strings.Join(turnsOf(live, semconv.TermaUserMessageEvent, semconv.TermaMessageIDKey), " "); got != wantPrompts {
		t.Fatalf("live prompt turns = %q, want %q", got, wantPrompts)
	}
	if got := strings.Join(turnsOf(replayed, semconv.TermaUserMessageEvent, semconv.TermaMessageIDKey), " "); got != wantPrompts {
		t.Fatalf("history prompt turns = %q, want %q", got, wantPrompts)
	}
	wantCalls := "step-1/turn-1 step-5/turn-5 step-8/turn-8"
	if got := strings.Join(turnsOf(live, semconv.TermaModelCallEvent, semconv.TermaModelCallIDKey), " "); got != wantCalls {
		t.Fatalf("live model call turns = %q, want %q", got, wantCalls)
	}
	if got := strings.Join(turnsOf(replayed, semconv.TermaModelCallEvent, semconv.TermaModelCallIDKey), " "); got != wantCalls {
		t.Fatalf("history model call turns = %q, want %q", got, wantCalls)
	}
	wantReplies := "step-1/turn-1 step-5/turn-5 step-8/turn-8"
	if got := strings.Join(turnsOf(live, semconv.TermaAssistantMessageEvent, semconv.TermaMessageIDKey), " "); got != wantReplies {
		t.Fatalf("live reply turns = %q, want %q", got, wantReplies)
	}
	if got := strings.Join(turnsOf(replayed, semconv.TermaAssistantMessageEvent, semconv.TermaMessageIDKey), " "); got != wantReplies {
		t.Fatalf("history reply turns = %q, want %q", got, wantReplies)
	}
	preTurnsOf := func(events []spool.Event) []string {
		var out []string
		for _, e := range hookruntest.Named(events, semconv.TermaSessionObservationEvent) {
			if e.Attrs[semconv.TermaHookEventKey] == "PreInvocation" {
				out = append(out, e.Attrs[semconv.TermaTurnIDKey].(string))
			}
		}
		return out
	}
	wantPre := "turn-1 turn-5 turn-8"
	if got := strings.Join(preTurnsOf(live), " "); got != wantPre {
		t.Fatalf("live PreInvocation observation turns = %q, want %q", got, wantPre)
	}
	if got := strings.Join(preTurnsOf(replayed), " "); got != wantPre {
		t.Fatalf("history PreInvocation observation turns = %q, want %q", got, wantPre)
	}
}

func TestAntigravityACPMixedShapePostToolUseDedupesByStep(t *testing.T) {
	root := hookruntest.InitRepo(t)
	home := isolatedHome(t)
	provider := filepath.Join(home, ".t3", "userdata", "providers", "antigravity", filepath.Base(t3Provider))
	appData := filepath.Join(provider, t3AppDataDir)
	const id = "d6fa2d72-58b6-45c8-b60c-70d2e4448a0e"
	dbPath := filepath.Join(appData, "conversations", id+".db")
	transcript := filepath.Join(appData, "brain", id, ".system_generated", "logs", antigravityTranscriptName)
	if err := os.MkdirAll(filepath.Dir(transcript), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dbPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	firstFile := filepath.Join(root, "first.go")
	secondFile := filepath.Join(root, "second.go")
	hookruntest.WriteFile(t, root, "first.go", "package main\n")
	hookruntest.WriteFile(t, root, "second.go", "package main\n")

	globalPolicy := hookruntest.Admitting(root)
	globalPolicy.Mode = "global"
	globalPolicy.IncludePrompts = true
	globalPolicy.IncludeToolContent = true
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
			Policy: globalPolicy, Agents: []string{Agent{}.Name()},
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
	t1Prompt := `{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-11-28T10:00:00Z","content":"edit two files"}`
	t1Call1 := `{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-28T10:00:01Z","model":"gemini-4-neon","input_tokens":50,"output_tokens":10,"tool_calls":[{"name":"write_to_file","args":{"TargetFile":"` + hookruntest.InJSON(firstFile) + `","CodeContent":"package main\n"}}]}`
	t1Done1 := `{"step_index":2,"source":"SYSTEM","type":"CODE_ACTION","status":"DONE","created_at":"2026-11-28T10:00:02Z"}`
	writeLines(t1Prompt, t1Call1, t1Done1)
	run(postToolUse, map[string]any{
		"stepIdx": 2,
		"error":   "",
		"toolCall": map[string]any{
			"name": "write_to_file",
			"args": map[string]any{"TargetFile": firstFile, "CodeContent": "package main\n"},
		},
	})

	t1Call2 := `{"step_index":3,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-28T10:00:03Z","model":"gemini-4-neon","input_tokens":60,"output_tokens":12,"tool_calls":[{"name":"replace_file_content","args":{"TargetFile":"` + hookruntest.InJSON(secondFile) + `","ReplacementContent":"package main\nfunc two() {}\n"}}]}`
	t1Done2 := `{"step_index":4,"source":"SYSTEM","type":"CODE_ACTION","status":"DONE","created_at":"2026-11-28T10:00:04Z"}`
	writeLines(t1Prompt, t1Call1, t1Done1, t1Call2, t1Done2)
	run(postToolUse, map[string]any{"stepIdx": 2, "error": ""})
	run(postInvocation, map[string]any{"invocationNum": 1, "initialNumSteps": 2})

	spooled := hookruntest.Spooled(t, sp)
	var tools []string
	for _, e := range hookruntest.Named(spooled, semconv.TermaToolCallEvent) {
		tools = append(tools, e.Attrs[semconv.GenAIToolNameKey].(string)+"/"+e.Attrs[semconv.GenAIToolCallIDKey].(string)+"/"+e.Attrs[semconv.TermaTurnIDKey].(string))
	}
	wantTools := "write_to_file/step-2/turn-1 replace_file_content/step-4/turn-1"
	if got := strings.Join(tools, " "); got != wantTools {
		t.Fatalf("mixed-shape tools = %q, want %q", got, wantTools)
	}
	var touched []string
	for _, e := range hookruntest.Named(spooled, semconv.TermaFilesTouchedEvent) {
		touched = append(touched, e.Attrs[semconv.GenAIToolNameKey].(string)+":"+hookruntest.Joined(e.Attrs[semconv.TermaFilesPathsKey]))
	}
	wantTouched := "write_to_file:first.go replace_file_content:second.go"
	if got := strings.Join(touched, " "); got != wantTouched {
		t.Fatalf("mixed-shape files touched = %q, want %q", got, wantTouched)
	}
}

func TestAntigravityACPCatchUpHookErrorAppliesOnlyToMatchingStep(t *testing.T) {
	root := hookruntest.InitRepo(t)
	home := isolatedHome(t)
	provider := filepath.Join(home, ".t3", "userdata", "providers", "antigravity", filepath.Base(t3Provider))
	appData := filepath.Join(provider, t3AppDataDir)
	const id = "e7fa2d72-58b6-45c8-b60c-70d2e4448a0f"
	dbPath := filepath.Join(appData, "conversations", id+".db")
	transcript := filepath.Join(appData, "brain", id, ".system_generated", "logs", antigravityTranscriptName)
	if err := os.MkdirAll(filepath.Dir(transcript), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dbPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	okFile := filepath.Join(root, "ok.go")
	failFile := filepath.Join(root, "fail.go")
	hookruntest.WriteFile(t, root, "ok.go", "package main\n")

	globalPolicy := hookruntest.Admitting(root)
	globalPolicy.Mode = "global"
	globalPolicy.IncludePrompts = true
	globalPolicy.IncludeToolContent = true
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
			Policy: globalPolicy, Agents: []string{Agent{}.Name()},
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
	t1Prompt := `{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-11-28T10:00:00Z","content":"two edits"}`
	t1Call1 := `{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-28T10:00:01Z","model":"gemini-4-neon","input_tokens":50,"output_tokens":10,"tool_calls":[{"name":"write_to_file","args":{"TargetFile":"` + hookruntest.InJSON(okFile) + `","CodeContent":"package main\n"}}]}`
	t1Done1 := `{"step_index":2,"source":"SYSTEM","type":"GENERIC","status":"DONE","created_at":"2026-11-28T10:00:01Z","content":"updated case \"USER_INPUT\" and \"PLANNER_RESPONSE\""}`
	t1Call2 := `{"step_index":3,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-28T10:00:02Z","model":"gemini-4-neon","input_tokens":60,"output_tokens":12,"tool_calls":[{"name":"write_to_file","args":{"TargetFile":"` + hookruntest.InJSON(failFile) + `","CodeContent":"package main\n"}}]}`
	t1Err2 := `{"step_index":4,"source":"SYSTEM","type":"CODE_ACTION","status":"ERROR","created_at":"2026-11-28T10:00:02Z","error":"permission denied"}`
	writeLines(t1Prompt, t1Call1, t1Done1, t1Call2, t1Err2)
	outcomes := readAntigravityStepOutcomes(transcript)
	if failed, ok := outcomes[2]; !ok || failed {
		t.Fatalf("outcomes[2] = (%v, %v), want (false, true)", failed, ok)
	}
	if failed, ok := outcomes[4]; !ok || !failed {
		t.Fatalf("outcomes[4] = (%v, %v), want (true, true)", failed, ok)
	}
	run(postToolUse, map[string]any{"stepIdx": 2, "error": "permission denied"})
	t1Call3 := `{"step_index":5,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-28T10:00:03Z","model":"gemini-4-neon","input_tokens":60,"output_tokens":12,"tool_calls":[{"name":"write_to_file","args":{"TargetFile":"` + hookruntest.InJSON(failFile) + `","CodeContent":"package main\n"}}]}`
	writeLines(t1Prompt, t1Call1, t1Done1, t1Call2, t1Err2, t1Call3)
	run(postToolUse, map[string]any{"stepIdx": 6, "error": "disk full"})
	run(postInvocation, map[string]any{"invocationNum": 1, "initialNumSteps": 3})

	spooled := hookruntest.Spooled(t, sp)
	var tools []string
	for _, e := range hookruntest.Named(spooled, semconv.TermaToolCallEvent) {
		tools = append(tools, e.Attrs[semconv.GenAIToolNameKey].(string)+"/"+e.Attrs[semconv.GenAIToolCallIDKey].(string)+"/"+e.Attrs[semconv.TermaOperationStatusKey].(string))
	}
	if got, want := strings.Join(tools, " "), "write_to_file/step-2/completed write_to_file/step-4/error write_to_file/step-6/error"; got != want {
		t.Fatalf("caught-up tools = %q, want %q", got, want)
	}
	touched := hookruntest.Named(spooled, semconv.TermaFilesTouchedEvent)
	if len(touched) != 1 || hookruntest.Joined(touched[0].Attrs[semconv.TermaFilesPathsKey]) != "ok.go" {
		t.Fatalf("files touched = %+v, want single ok.go touch", touched)
	}
}

func TestAntigravityACPBidirectionalToolStepDedupe(t *testing.T) {
	root := hookruntest.InitRepo(t)
	home := isolatedHome(t)
	provider := filepath.Join(home, ".t3", "userdata", "providers", "antigravity", filepath.Base(t3Provider))
	appData := filepath.Join(provider, t3AppDataDir)
	const id = "f8fa2d72-58b6-45c8-b60c-70d2e4448a10"
	dbPath := filepath.Join(appData, "conversations", id+".db")
	transcript := filepath.Join(appData, "brain", id, ".system_generated", "logs", antigravityTranscriptName)
	if err := os.MkdirAll(filepath.Dir(transcript), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dbPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	fileA := filepath.Join(root, "a.go")
	fileB := filepath.Join(root, "b.go")
	hookruntest.WriteFile(t, root, "a.go", "package main\n")
	hookruntest.WriteFile(t, root, "b.go", "package main\n")

	globalPolicy := hookruntest.Admitting(root)
	globalPolicy.Mode = "global"
	globalPolicy.IncludePrompts = true
	globalPolicy.IncludeToolContent = true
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
			Policy: globalPolicy, Agents: []string{Agent{}.Name()},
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
	t1Prompt := `{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"2026-11-28T10:00:00Z","content":"parallel edits"}`
	t1Batch := `{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-28T10:00:01Z","model":"gemini-4-neon","input_tokens":50,"output_tokens":10,"tool_calls":[{"name":"write_to_file","args":{"TargetFile":"` + hookruntest.InJSON(fileA) + `","CodeContent":"package main\n"}},{"name":"replace_file_content","args":{"TargetFile":"` + hookruntest.InJSON(fileB) + `","ReplacementContent":"package main\nfunc b() {}\n"}}]}`
	t1DoneA := `{"step_index":2,"source":"SYSTEM","type":"CODE_ACTION","status":"DONE","created_at":"2026-11-28T10:00:02Z"}`
	t1DoneB := `{"step_index":3,"source":"SYSTEM","type":"CODE_ACTION","status":"DONE","created_at":"2026-11-28T10:00:03Z"}`
	writeLines(t1Prompt, t1Batch, t1DoneA, t1DoneB)
	run(postToolUse, map[string]any{"stepIdx": 2, "error": ""})
	run(postToolUse, map[string]any{
		"stepIdx": 3,
		"error":   "",
		"toolCall": map[string]any{
			"name": "replace_file_content",
			"args": map[string]any{"TargetFile": fileB, "ReplacementContent": "package main\nfunc b() {}\n"},
		},
	})
	run(postInvocation, map[string]any{"invocationNum": 1, "initialNumSteps": 2})

	spooled := hookruntest.Spooled(t, sp)
	var tools []string
	for _, e := range hookruntest.Named(spooled, semconv.TermaToolCallEvent) {
		tools = append(tools, e.Attrs[semconv.GenAIToolNameKey].(string)+"/"+e.Attrs[semconv.GenAIToolCallIDKey].(string))
	}
	if got, want := strings.Join(tools, " "), "write_to_file/step-2 replace_file_content/step-3"; got != want {
		t.Fatalf("bidirectional dedupe tools = %q, want %q", got, want)
	}
	var touched []string
	for _, e := range hookruntest.Named(spooled, semconv.TermaFilesTouchedEvent) {
		touched = append(touched, e.Attrs[semconv.GenAIToolNameKey].(string)+":"+hookruntest.Joined(e.Attrs[semconv.TermaFilesPathsKey]))
	}
	if got, want := strings.Join(touched, " "), "write_to_file:a.go replace_file_content:b.go"; got != want {
		t.Fatalf("bidirectional dedupe files touched = %q, want %q", got, want)
	}
}
