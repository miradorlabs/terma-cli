package builtin

import (
	"bytes"
	"encoding/json"
	"strconv"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/coach"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

func TestCoachReportsOnlyWhatItSawInTheSameRepository(t *testing.T) {
	excluded, collected := hookruntest.InitRepo(t), hookruntest.InitRepo(t)
	t.Setenv("CODEX_HOME", t.TempDir())
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	var names []string
	for _, a := range reg.All() {
		names = append(names, a.Name())
	}
	for agent, events := range map[string][]string{
		"claude":      {"post-tool-use-failure"},
		"codex":       {"codex-post-tool-use"},
		"copilot":     {"copilot-post-tool-use-failure"},
		"cursor":      {"cursor-post-tool-use-failure"},
		"grok":        {"grok-post-tool-use"},
		"omp":         {"omp-tool"},
		"opencode":    {"opencode-tool"},
		"pi":          {"pi-coach-tool"},
		"antigravity": {"antigravity-post-tool-use", "antigravity-pre-invocation"},
	} {
		t.Run(agent, func(t *testing.T) {
			stateDir := t.TempDir()
			hookruntest.CoachOn(t, stateDir)
			calls := 0
			fail := func(root, tool string) (nudges []spool.Event) {
				t.Helper()
				calls++
				id := "call-" + strconv.Itoa(calls)
				input := map[string]any{"command": "make " + tool}
				var response any = map[string]any{"exit_code": 1, "stderr": "boom"}
				if agent == "codex" {
					response = "boom"
				}
				sp, err := hookruntest.OpenSpool(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				for _, event := range events {
					payload, err := json.Marshal(map[string]any{
						"session_id": "sess-1", "conversation_id": "sess-1", "conversationId": "sess-1",
						"cwd": root, "workspacePaths": []string{root}, "workspace_roots": []string{root},
						"tool_name": tool, "tool": tool, "toolCall": map[string]any{"name": tool, "args": input},
						"tool_use_id": id, "tool_call_id": id, "call_id": id, "tool_input": input, "input": input, "args": input,
						"tool_response": response, "tool_result": map[string]any{"result_type": "failure", "text_result_for_llm": "boom"},
						"is_error": true, "failed": true, "error": "boom", "error_message": "boom", "invocationNum": 1, "initialNumSteps": 2,
					})
					if err != nil {
						t.Fatal(err)
					}
					env := hookrun.Env{StateDir: stateDir, Now: time.Now(), Cwd: t.TempDir(), Policy: hookruntest.Admitting(collected), Spool: sp, Version: "test",
						Project: hookruntest.ProjectID, Agents: names, ConsentForTool: reg.ConsentForTool, Stdin: bytes.NewReader(payload), Stdout: &bytes.Buffer{},
						Getenv: func(k string) string {
							if k == coach.HeadlessEnv {
								return "1"
							}
							return ""
						}}
					if err := reg.Handlers()[event](t.Context(), env); err != nil {
						t.Fatal(err)
					}
				}
				for _, e := range hookruntest.Named(hookruntest.Spooled(t, sp), semconv.TermaNudgeEvent) {
					if kind := e.Attrs[semconv.TermaNudgeKindKey]; kind == semconv.TermaNudgeKindFail || kind == semconv.TermaNudgeKindLoop {
						nudges = append(nudges, e)
					}
				}
				return nudges
			}
			fail(excluded, "shell")
			fail(excluded, "shell")
			for range 2 {
				if got := fail(collected, "shell"); len(got) != 0 {
					t.Fatalf("the excluded repository's failures were reported: %+v", got)
				}
			}
			got := fail(collected, "shell")
			if len(got) != 1 || hookruntest.Num(got[0].Attrs[semconv.TermaNudgeCountKey]) != 3 {
				t.Fatalf("three failures in one repository were not reported once: %+v", got)
			}
		})
	}
}
