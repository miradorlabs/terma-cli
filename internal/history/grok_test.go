package history

import (
	"context"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/builtin"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/relay"
	"github.com/miradorlabs/terma-cli/internal/relay/shape"
)

const (
	grokTestSession = "01a20a89-78f7-78d3-a723-6fbb4e3046b7"
	grokTestPrompt  = "f2840af0-0251-4173-83ad-3d500b99e591"
)

func grokTestLine(t *testing.T, seq int, at time.Time, update map[string]any) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{"timestamp": at.Unix(), "timestamp_us": at.UnixMicro(), "method": "session/update",
		"params": map[string]any{"sessionId": grokTestSession, "update": update, "_meta": map[string]any{"eventId": grokTestSession + "-" + string(rune('a'+seq))}}})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func grokHistorySegments(t *testing.T) (string, []agents.HistorySegment) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("grok history is not read on Windows")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("GROK_HOME", filepath.Join(home, ".grok"))
	repo := initTestGitRepo(t, "https://github.com/org-a/repo-a.git")
	file := filepath.Join(repo, "main.go")
	if err := os.WriteFile(file, []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
	step := func(i int) time.Time { return at.Add(time.Duration(i) * time.Second) }
	lines := []string{
		grokTestLine(t, 0, step(1), map[string]any{"sessionUpdate": "user_message_chunk", "content": map[string]any{"type": "text", "text": "SECRET-PROMPT"}, "_meta": map[string]any{"modelId": "grok-4.7", "promptIndex": 0}}),
		grokTestLine(t, 1, step(2), map[string]any{"sessionUpdate": "tool_call", "toolCallId": "call-1", "rawInput": map[string]any{"file_path": file, "old_string": "SECRET-OLD", "new_string": "SECRET-NEW"}, "_meta": map[string]any{"x.ai/tool": map[string]any{"name": "search_replace"}}}),
		grokTestLine(t, 2, step(3), map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": "call-1", "status": "completed", "rawOutput": map[string]any{"type": "SearchReplace", "EditsApplied": map[string]any{"tool_output_for_prompt": "SECRET-OUTPUT"}}}),
		grokTestLine(t, 3, step(4), map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": "SECRET-REPLY"}}),
		grokTestLine(t, 4, step(5), map[string]any{"sessionUpdate": "turn_completed", "prompt_id": grokTestPrompt, "stop_reason": "end_turn", "usage": map[string]any{
			"inputTokens": 10, "outputTokens": 2, "totalTokens": 12, "modelCalls": 1, "modelUsage": map[string]any{"grok-4.7-build": map[string]any{"inputTokens": 10, "outputTokens": 2, "totalTokens": 12, "modelCalls": 1, "costUsdTicks": 120000}}}}),
	}
	dir := filepath.Join(home, ".grok", "sessions", strings.ReplaceAll(url.QueryEscape(repo), "+", "%20"), grokTestSession)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	summary, _ := json.Marshal(map[string]any{"info": map[string]any{"id": grokTestSession, "cwd": repo}, "generated_title": "SECRET-TITLE",
		"git_root_dir": repo, "git_remotes": []string{"https://github.com/org-a/repo-a.git"}, "session_kind": "headless", "updated_at": step(9).Format(time.RFC3339Nano)})
	for name, body := range map[string]string{"summary.json": string(summary), "updates.jsonl": strings.Join(lines, "\n") + "\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		_ = os.Chtimes(filepath.Join(dir, name), step(10), step(10))
	}
	var src agents.HistorySource
	for _, s := range builtin.Agents("").With[agents.HistorySource]() {
		if s.SourceSystem() == "grok" {
			src = s
		}
	}
	if src == nil {
		t.Fatal("grok is not a history source")
	}
	files, err := src.DiscoverHistory(context.Background(), agents.HistoryDiscoverOptions{})
	if err != nil || len(files) != 1 {
		t.Fatalf("discovered %v (%v)", files, err)
	}
	var segs []agents.HistorySegment
	err = src.ReadHistory(context.Background(), files[0], agents.HistoryReadOptions{IncludeSupplemental: true,
		RoutesWith: func(_, _, origin string, outsideGit bool) bool {
			return !outsideGit && origin == "github.com/org-a/repo-a"
		}},
		func(s agents.HistorySegment) error { segs = append(segs, s); return nil })
	if err != nil || len(segs) == 0 {
		t.Fatalf("read %d segments (%v)", len(segs), err)
	}
	return repo, segs
}

func TestGrokHistoryFollowsTheTeamsContentPolicy(t *testing.T) {
	repo, segs := grokHistorySegments(t)
	stamp := relay.StampOptions{ProjectID: "p1", Version: "test", Checkout: relay.CheckoutInfo{Origin: "github.com/org-a/repo-a", Remote: "https://github.com/org-a/repo-a.git", Root: repo, Cwd: repo}}
	filter := relay.NewContentFilter(builtin.Agents("").With[shape.Capturer]())
	prompts := []string{"SECRET-PROMPT", "SECRET-REPLY", "SECRET-TITLE"}
	tools := []string{"SECRET-OLD", "SECRET-OUTPUT"}
	for _, tc := range []struct {
		name                 string
		prompts, toolContent bool
	}{
		{"metadata only", false, false},
		{"prompts only", true, false},
		{"tool content only", false, true},
		{"everything", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pol := config.Policy{Mode: config.ModeRepo, IncludePrompts: tc.prompts, IncludeToolContent: tc.toolContent}
			var sent strings.Builder
			records := 0
			for _, seg := range segs {
				prepared, n := PrepareSegment(seg, filter, pol, stamp)
				records += n
				if prepared.Logs != nil {
					b, err := proto.Marshal(prepared.Logs)
					if err != nil {
						t.Fatal(err)
					}
					sent.Write(b)
				}
			}
			text := sent.String()
			for _, s := range prompts {
				if strings.Contains(text, s) != tc.prompts {
					t.Errorf("%s sent = %v, want %v", s, !tc.prompts, tc.prompts)
				}
			}
			for _, s := range tools {
				if strings.Contains(text, s) != tc.toolContent {
					t.Errorf("%s sent = %v, want %v", s, !tc.toolContent, tc.toolContent)
				}
			}
			for _, kept := range []string{"grok_code.api_request", "cost_usd_micros", "grok_code.tool_result", "terma.files.touched", "terma.user.message", grokTestPrompt} {
				if !strings.Contains(text, kept) {
					t.Errorf("%s did not leave", kept)
				}
			}
			if records < 5 {
				t.Errorf("only %d records left", records)
			}
		})
	}
}
