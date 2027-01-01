package builtin

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/gitx"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

func TestAWriteOverTheInputLimitIsStillRecorded(t *testing.T) {
	t.Setenv("CODEX_HOME", t.TempDir())
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	t.Setenv("ANTIGRAVITY_CONVERSATION_ID", "")
	const id = "7c9e6679-7425-40de-944b-e07fc1f90ae7"
	content := strings.Repeat("a line of the file\n", hookrun.MaxInput/16)
	patch := "*** Begin Patch\n*** Add File: src/other.go\n" + content + "*** Add File: src/big.go\n" + content + "*** End Patch"
	type object = map[string]any
	for _, tc := range []struct {
		name, event string
		payload     func(file string) object
		call        bool
	}{
		{"claude", "post-tool-use", func(file string) object {
			return object{"tool_name": "Write", "tool_use_id": "call_1", "tool_input": object{"content": content, "file_path": file},
				"tool_response": object{"originalFile": content, "structuredPatch": []object{{"lines": strings.SplitAfter(content, "\n")}}}}
		}, false},
		{"codex", "codex-post-tool-use", func(string) object {
			return object{"tool_name": "apply_patch", "tool_use_id": "call_1", "tool_input": object{"command": patch}}
		}, false},
		{"copilot", "copilot-post-tool-use", func(file string) object {
			return object{"tool_name": "Write", "tool_input": object{"file_text": content, "path": file}, "tool_result": object{"result_type": "success"}}
		}, false},
		{"copilot patch", "copilot-post-tool-use", func(string) object {
			return object{"tool_name": "Edit", "tool_input": patch, "tool_result": object{"result_type": "success"}}
		}, false},
		{"cursor", "cursor-file-edit", func(file string) object {
			return object{"edits": []object{{"old_string": "", "new_string": content}}, "file_path": file}
		}, false},
		{"grok", "grok-post-tool-use", func(file string) object {
			return object{"tool_name": "write", "tool_use_id": "call_1", "tool_input": object{"content": content, "file_path": file},
				"tool_response": object{"type": "SearchReplace", "EditsApplied": object{"new_string": content}}}
		}, false},
		{"antigravity", "antigravity-post-tool-use", func(file string) object {
			return object{"stepIdx": 2, "error": "", "toolCall": object{"name": "write_file", "args": object{"Content": content, "Overwrite": true, "Path": file}}}
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, stateDir, sp := hookruntest.Project(t)
			file := filepath.Join(root, "src", "big.go")
			hookruntest.WriteFile(t, root, "src/big.go", "package src\n")
			payload := tc.payload(file)
			payload["session_id"], payload["conversation_id"], payload["conversationId"] = id, id, id
			payload["cwd"], payload["workspacePaths"], payload["workspace_roots"] = root, []string{root}, []string{root}
			raw, _ := json.Marshal(payload)
			if len(raw) <= hookrun.MaxInput {
				t.Fatalf("the payload is only %d bytes", len(raw))
			}
			claimed := false
			env := hookrun.Env{StateDir: stateDir, Now: time.Now(), Cwd: root, Policy: hookruntest.Admitting(root), Stdin: strings.NewReader(string(raw)), Spool: sp, Version: "test",
				Project: hookruntest.ProjectID, OnClaim: func(string) { claimed = true }}
			handle, ok := reg.Handlers()[tc.event]
			if !ok {
				t.Fatalf("no handler for %s", tc.event)
			}
			if err := handle(context.Background(), env); err != nil {
				t.Fatal(err)
			}
			events := hookruntest.Spooled(t, sp)
			touched := hookruntest.Named(events, semconv.TermaFilesTouchedEvent)
			if len(touched) != 1 || touched[0].SessionID != id || !strings.Contains(hookruntest.Joined(touched[0].Attrs[semconv.TermaFilesPathsKey]), "src/big.go") {
				t.Fatalf("touched = %+v, want src/big.go", touched)
			}
			if calls := hookruntest.Named(events, semconv.TermaToolCallEvent); tc.call != (len(calls) == 1) {
				t.Errorf("recorded %d tool calls", len(calls))
			}
			if !claimed {
				t.Error("the hook did not claim its session")
			}
			if sent, _ := json.Marshal(events); len(sent) > 64<<10 {
				t.Errorf("the events take %d bytes", len(sent))
			}

			if _, err := gitx.Git(context.Background(), root, "add", "src"); err != nil {
				t.Fatal(err)
			}
			msg := filepath.Join(t.TempDir(), "COMMIT_EDITMSG")
			if err := os.WriteFile(msg, []byte("agent work\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			env.Args, env.Stdin = []string{msg, "message"}, strings.NewReader("")
			if err := hookrun.PrepareCommitMsg(context.Background(), env); err != nil {
				t.Fatal(err)
			}
			if stamped, _ := os.ReadFile(msg); !strings.Contains(string(stamped), "Agent-Session-Id: "+id) {
				t.Errorf("the commit is not attributed:\n%s", stamped)
			}
		})
	}
}

func TestACursorToolCallOverTheInputLimitIsStillRecorded(t *testing.T) {
	root, stateDir, sp := hookruntest.Project(t)
	raw, _ := json.Marshal(map[string]any{
		"conversation_id": "conv_1", "workspace_roots": []string{root}, "tool_name": "Write", "tool_use_id": "call_1", "duration": 12,
		"tool_input": map[string]any{"content": strings.Repeat("x", hookrun.MaxInput)},
	})
	env := hookrun.Env{StateDir: stateDir, Now: time.Now(), Cwd: root, Policy: hookruntest.Admitting(root), Stdin: strings.NewReader(string(raw)), Spool: sp, Version: "test", Project: hookruntest.ProjectID}
	if err := reg.Handlers()["cursor-post-tool-use"](context.Background(), env); err != nil {
		t.Fatal(err)
	}
	calls := hookruntest.Named(hookruntest.Spooled(t, sp), semconv.TermaToolCallEvent)
	if len(calls) != 1 || calls[0].Attrs[semconv.GenAIToolCallIDKey] != "call_1" {
		t.Fatalf("calls = %+v", calls)
	}
}
