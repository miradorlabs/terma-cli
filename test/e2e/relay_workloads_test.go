package e2e

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func telemetryShape(e telemetryEvidence) map[string]int {
	out := map[string]int{}
	for _, r := range e.logs {
		if termaService(r.Resource) {
			continue
		}
		name := r.Attrs["event.name"]
		if k := r.Attrs["event.kind"]; k != "" {
			name += "/" + k
		}
		out["log "+name]++
	}
	for _, s := range e.spans {
		out["span "+s.Name]++
	}
	for _, m := range e.metrics {
		out["metric "+m.Proto.GetName()] = 1
	}
	return out
}

func volatile(key string) bool {
	if sometimes(key) {
		return true
	}
	for _, v := range []string{"log codex.startup_phase", "span receiving", "span append_items", "span persist_rollout_items",
		"span realtime_conversation", "span send_raw_response_items", "span record_conversation_items", "span run_hooks_and_record_inputs",
		"span codex.hooks.command", "log codex.sse_event/",
		"span auth", "span fs.get_metadata"} {
		if strings.HasPrefix(key, v) {
			return true
		}
	}
	return false
}

func sometimes(key string) bool {
	return key == "log retention_sweep" || strings.HasPrefix(key, "metric codex.rollout.persistence.") ||
		key == "log opencode.session.title"
}

func (sb *Sandbox) endedCleanly() bool {
	entries, _ := os.ReadDir(sb.payloadDir())
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), "session-end.json") {
			return true
		}
	}
	return false
}

func compareShapes(t *testing.T, direct, relayed map[string]int, unshut bool) {
	t.Helper()
	keys := make([]string, 0, len(direct))
	for k := range direct {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		got := relayed[k]
		switch {
		case got == 0 && sometimes(k):
			Note(t.Name(), k+": not emitted in the relayed run (the harness's own schedule)")
		case unshut && got < direct[k]:
			Note(t.Name(), fmt.Sprintf("%s: %d of %d — the relayed run's agent exited without its shutdown", k, got, direct[k]))
		case got == 0:
			t.Errorf("%s: the direct export delivered %d, the relay none", k, direct[k])
		case got < direct[k] && !volatile(k):
			t.Errorf("%s: the direct export delivered %d, the relay %d", k, direct[k], got)
		}
	}
	var extra []string
	for k := range relayed {
		if direct[k] == 0 {
			extra = append(extra, k)
		}
	}
	if len(extra) > 0 {
		sort.Strings(extra)
		Note(t.Name(), "relayed only: "+strings.Join(extra, ", "))
	}
}

func runBoth(t *testing.T, b Binary, sandbox func(t *testing.T) *Sandbox, run func(t *testing.T, sb *Sandbox)) {
	t.Helper()
	var direct map[string]int
	directEnded := false
	t.Run("direct", func(t *testing.T) {
		TakesCensus(t, b)
		sb := sandbox(t)
		run(t, sb)
		time.Sleep(6 * time.Second)
		direct = telemetryShape(sb.Receiver.evidence())
		directEnded = sb.endedCleanly()
		ObserveFields(b, sb.Receiver.Requests())
	})
	t.Run("relay", func(t *testing.T) {
		track(t)
		sb := sandbox(t)
		sb.UseRelay(RelayOptions{Start: true, Content: true})
		run(t, sb)
		time.Sleep(6 * time.Second)
		sb.WaitRelaySettled(30 * time.Second)
		relayed := telemetryShape(sb.Receiver.evidence())
		sb.StopRelay()
		c := sb.RelayStats()
		noteRelayStats(t, c)
		failUnclassified(t, c)
		if len(direct) == 0 {
			t.Fatal("the direct run delivered nothing to compare with")
		}
		unshut := directEnded && !sb.endedCleanly()
		compareShapes(t, direct, relayed, unshut)
		if n := sum(c, "dropped."); n > 0 {
			t.Errorf("the relay dropped %d records of an opted-in session: %v", n, c)
		}
		if sum(c, "received.") != sum(c, "forwarded.") {
			t.Errorf("the relay kept back part of what the agent sent: %v", c)
		}
	})
}

type claudeStep []map[string]any

func claudeWorkloadProvider(calls *atomic.Int32, steps []claudeStep, failFirst bool) http.Handler {
	var failed atomic.Bool
	var stepped atomic.Int32
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/v1/messages") {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{}`)
			return
		}
		if failFirst && failed.CompareAndSwap(false, true) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(529)
			fmt.Fprint(w, `{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`)
			return
		}
		call := int(calls.Add(1))
		var req struct {
			Tools []json.RawMessage `json:"tools"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		step := 0
		if len(req.Tools) > 0 {
			step = int(stepped.Add(1))
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("request-id", fmt.Sprintf("req_wl_%d", call))
		emit := func(name string, payload any) {
			data, _ := json.Marshal(payload)
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, data)
		}
		emit("message_start", map[string]any{"type": "message_start", "message": map[string]any{"id": fmt.Sprintf("msg_wl_%d", call), "type": "message", "role": "assistant", "model": "claude-haiku-4-5", "content": []any{}, "stop_reason": nil, "stop_sequence": nil, "usage": map[string]any{"input_tokens": 12, "output_tokens": 0}}})
		stop := "end_turn"
		if step > 0 && step <= len(steps) && len(steps[step-1]) > 0 {
			stop = "tool_use"
			for i, tool := range steps[step-1] {
				emit("content_block_start", map[string]any{"type": "content_block_start", "index": i, "content_block": map[string]any{"type": "tool_use", "id": fmt.Sprintf("toolu_wl_%d_%d", call, i), "name": tool["name"], "input": map[string]any{}}})
				input, _ := json.Marshal(tool["input"])
				emit("content_block_delta", map[string]any{"type": "content_block_delta", "index": i, "delta": map[string]any{"type": "input_json_delta", "partial_json": string(input)}})
				emit("content_block_stop", map[string]any{"type": "content_block_stop", "index": i})
			}
		} else {
			emit("content_block_start", map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "text", "text": ""}})
			emit("content_block_delta", map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "text_delta", "text": "TERMA_TELEMETRY_REPLY ✓ — مرحبا — 你好"}})
			emit("content_block_stop", map[string]any{"type": "content_block_stop", "index": 0})
		}
		emit("message_delta", map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": stop, "stop_sequence": nil}, "usage": map[string]any{"output_tokens": 4}})
		emit("message_stop", map[string]any{"type": "message_stop"})
	})
}

func bash(cmd string) map[string]any {
	return map[string]any{"name": "Bash", "input": map[string]any{"command": cmd, "description": "workload"}}
}

func TestRelayWorkloadsClaude(t *testing.T) {
	forEachClaude(t, func(t *testing.T, b Binary, _ bool) {
		ProvesAll(t, b, "relay.equivalent")
		t.Setenv("ANTHROPIC_API_KEY", "synthetic-telemetry-key")
		file := func(sb *Sandbox) string { return filepath.Join(sb.Repo, "work.txt") }
		workloads := []struct {
			name      string
			steps     func(sb *Sandbox) []claudeStep
			tools     string
			failFirst bool
			prompt    string
		}{
			{"reply", func(*Sandbox) []claudeStep { return nil }, "", false, "Say hello."},
			{"bash", func(*Sandbox) []claudeStep { return []claudeStep{{bash("printf ok")}} }, "Bash", false, "Run it."},
			{"bash-fails", func(*Sandbox) []claudeStep { return []claudeStep{{bash("echo nope >&2; exit 3")}} }, "Bash", false, "Run it."},
			{"large-output", func(*Sandbox) []claudeStep { return []claudeStep{{bash("head -c 400000 /dev/zero | tr '\\\\0' x")}} }, "Bash", false, "Run it."},
			{"many-tools", func(*Sandbox) []claudeStep {
				var s []claudeStep
				for i := range 8 {
					s = append(s, claudeStep{bash(fmt.Sprintf("printf step-%d", i))})
				}
				return s
			}, "Bash", false, "Run them."},
			{"parallel-tools", func(*Sandbox) []claudeStep {
				return []claudeStep{{bash("printf a"), bash("printf b"), bash("printf c")}}
			}, "Bash", false, "Run them together."},
			{"file-tools", func(sb *Sandbox) []claudeStep {
				return []claudeStep{
					{{"name": "Write", "input": map[string]any{"file_path": file(sb), "content": "one\n"}}},
					{{"name": "Read", "input": map[string]any{"file_path": file(sb)}}},
					{{"name": "Edit", "input": map[string]any{"file_path": file(sb), "old_string": "one", "new_string": "two"}}},
				}
			}, "Write,Read,Edit", false, "Edit the file."},
			{"subagent", func(*Sandbox) []claudeStep {
				return []claudeStep{{{"name": "Agent", "input": map[string]any{"description": "check", "prompt": "Reply.", "subagent_type": "general-purpose"}}}}
			}, "Agent", false, "Use a subagent."},
			{"unicode", func(*Sandbox) []claudeStep { return []claudeStep{{bash("printf '✓ مرحبا 你好 🚀'")}} }, "Bash", false, "Grüße ✓ — مرحبا — 你好 🚀"},
			{"provider-overloaded", func(*Sandbox) []claudeStep { return nil }, "", true, "Say hello."},
		}
		for _, w := range workloads {
			t.Run(w.name, func(t *testing.T) {
				t.Parallel()
				runBoth(t, b, func(t *testing.T) *Sandbox {
					return New(t, Isolated, WithClaude(b))
				}, func(t *testing.T, sb *Sandbox) {
					var calls atomic.Int32
					provider := httptest.NewServer(claudeWorkloadProvider(&calls, w.steps(sb), w.failFirst))
					defer provider.Close()
					sb.ClaudeBaseURL = provider.URL
					args := []string{"--max-turns", "12", "--permission-mode", "acceptEdits"}
					if w.tools != "" {
						args = append(args, "--tools", w.tools, "--allowedTools", w.tools)
					}
					sb.ClaudeHeadless(RouteAPIKey, w.prompt, args...)
				})
			})
		}
	})
}

func codexWorkloadProvider(calls *atomic.Int32, cmds []string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/responses") {
			http.NotFound(w, r)
			return
		}
		var request map[string]any
		_ = json.NewDecoder(r.Body).Decode(&request)
		call := calls.Add(1)
		if int(call) > len(cmds) {
			writeCodexResponse(w, call, map[string]any{"type": "message", "id": "msg_wl", "role": "assistant", "status": "completed", "content": []any{map[string]any{"type": "output_text", "text": "TERMA_TELEMETRY_REPLY", "annotations": []any{}}}})
			return
		}
		cmd := cmds[call-1]
		tool, args := "exec_command", ""
		defs, _ := request["tools"].([]any)
		for _, raw := range defs {
			entry, _ := raw.(map[string]any)
			switch name, _ := entry["name"].(string); name {
			case "exec_command", "shell_command":
				tool = name
			case "shell":
				if tool == "exec_command" {
					tool = "shell"
				}
			}
		}
		if tool == "shell" {
			data, _ := json.Marshal(map[string]any{"command": []string{"/bin/sh", "-c", cmd}})
			args = string(data)
		} else {
			data, _ := json.Marshal(map[string]any{"command": cmd, "cmd": cmd})
			args = string(data)
		}
		writeCodexResponse(w, call, map[string]any{"type": "function_call", "id": fmt.Sprintf("fc_wl_%d", call), "call_id": fmt.Sprintf("call_wl_%d", call), "name": tool, "arguments": args})
	})
}

func TestRelayWorkloadsCodex(t *testing.T) {
	forEachCodex(t, func(t *testing.T, b Binary, _ bool) {
		ProvesAll(t, b, "relay.equivalent")
		t.Setenv("OPENAI_API_KEY", "synthetic-telemetry-key")
		workloads := []struct {
			name string
			cmds []string
		}{
			{"reply", nil},
			{"shell", []string{"printf ok"}},
			{"shell-fails", []string{"echo nope >&2; exit 3"}},
			{"large-output", []string{"head -c 400000 /dev/zero | tr '\\0' x"}},
			{"many-tools", []string{"printf 1", "printf 2", "printf 3", "printf 4", "printf 5", "printf 6"}},
			{"writes-a-file", []string{"printf 'hello ✓\\n' > work.txt && cat work.txt"}},
		}
		for _, w := range workloads {
			t.Run(w.name, func(t *testing.T) {
				t.Parallel()
				runBoth(t, b, func(t *testing.T) *Sandbox {
					return New(t, Isolated, WithCodex(b))
				}, func(t *testing.T, sb *Sandbox) {
					var calls atomic.Int32
					provider := httptest.NewServer(codexWorkloadProvider(&calls, w.cmds))
					defer provider.Close()
					sb.CodexExec(RouteAPIKey, "Do the task. TERMA_WORKLOAD", fixtureCodexArgs(provider.URL)...)
				})
			})
		}
	})
}

func openAIToolCallProvider(calls *atomic.Int32, tool string, args map[string]any) http.Handler {
	reply := openAIChatProvider(calls)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if tool == "" || calls.Load() > 0 || !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			reply.ServeHTTP(w, r)
			return
		}
		_, _ = io.Copy(io.Discard, r.Body)
		calls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		arguments, _ := json.Marshal(args)
		emit := func(v any) {
			data, _ := json.Marshal(v)
			fmt.Fprintf(w, "data: %s\n\n", data)
		}
		emit(map[string]any{"id": "chatcmpl_tool", "object": "chat.completion.chunk", "created": 1, "model": "m", "choices": []any{map[string]any{"index": 0, "delta": map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"index": 0, "id": "call_oc_1", "type": "function", "function": map[string]any{"name": tool, "arguments": string(arguments)}}}}}}})
		emit(map[string]any{"id": "chatcmpl_tool", "object": "chat.completion.chunk", "created": 1, "model": "m", "choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": "tool_calls"}}, "usage": map[string]any{"prompt_tokens": 12, "completion_tokens": 4, "total_tokens": 16}})
		fmt.Fprint(w, "data: [DONE]\n\n")
	})
}

func TestRelayWorkloadsOpenCode(t *testing.T) {
	forEachOpenCode(t, func(t *testing.T, b Binary, _ bool) {
		ProvesAll(t, b, "relay.equivalent")
		for _, w := range []struct{ name, cmd string }{{"reply", ""}, {"bash", "printf ok"}} {
			t.Run(w.name, func(t *testing.T) {
				t.Parallel()
				var provider *httptest.Server
				var calls atomic.Int32
				runBoth(t, b, func(t *testing.T) *Sandbox {
					sb := New(t, Isolated)
					calls.Store(0)
					var steps []openCodeStep
					if w.cmd != "" {
						steps = []openCodeStep{{calls: []openCodeCall{openCodeCallFor(b, "call_oc_1", openCodeIntent{shell: w.cmd, description: "workload"})}}}
					}
					provider = httptest.NewServer(openCodeScriptedProvider(&calls, steps...))
					t.Cleanup(provider.Close)
					sb.UseOpenCodeProvider(provider.URL)
					sb.UseOpenCode(b)
					return sb
				}, func(t *testing.T, sb *Sandbox) {
					sb.directOpenCode()
					sb.OpenCodeRun(b, sb.Repo, "", "Do the task. TERMA_WORKLOAD")
					if w.cmd != "" && calls.Load() < 2 {
						t.Errorf("the workload's shell call did not run: %d conversation requests", calls.Load())
					}
				})
			})
		}
	})
}
