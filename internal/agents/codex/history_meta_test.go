package codex

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/agents"
)

func TestMalformedSessionMetaCannotLoseGitEvidence(t *testing.T) {
	for _, meta := range []string{`{"git":{"repository_url":123}}`, `{"cli_version":1,"git":{"repository_url":"https://github.com/org/repo"}}`, `null`} {
		for _, scan := range []bool{false, true} {
			p := newCodexHistoryParser("s", false, scan, func(agents.HistorySegment) error { return nil })
			if err := p.handleLine([]byte(`{"type":"session_meta","payload":`+meta+"}"), 0); err == nil {
				t.Errorf("scan=%t accepted malformed metadata %s", scan, meta)
			}
		}
	}
}

func TestCodexCwdIsIndependentOfOptionalModelData(t *testing.T) {
	for _, update := range []string{
		`{"type":"turn_context","payload":{"model_context_window":"unknown","cwd":"/private"}}`,
		`{"type":"event_msg","payload":{"type":"thread_settings_applied","thread_settings":{"model":{},"cwd":"/private"}}}`,
	} {
		lines := []string{
			`{"type":"session_meta","payload":{"cwd":"/work","git":{"repository_url":"https://github.com/org/repo"}}}`,
			update,
			`{"type":"event_msg","payload":{"type":"user_message","message":"private prompt"}}`,
		}
		path := writeCodexRollout(t, t.TempDir(), "rollout-ctx.jsonl", strings.Join(lines, "\n"), 0600)
		for _, scan := range []bool{true, false} {
			segs := readCodexShapes(t, agents.HistoryFile{SessionID: "ctx", Path: path}, true, scan)
			if len(segs) != 1 || segs[0].Cwd != "/private" || segs[0].FallbackRepoURL != "" || segs[0].RecordCount < 2 {
				t.Errorf("scan=%t after %s: %+v", scan, update, segs)
			}
		}
	}
}

func TestCodexRejectsUnreadableRoutingUpdates(t *testing.T) {
	const change = `{"type":"turn_context","payload":{"cwd":"/private"}}`
	for _, line := range []string{
		"\x00" + change,
		"\ufeff" + change,
		change[1:],
		"null",
		`{"type":"turn_context","payload":{"cwd":3}}`,
		`{"type":"turn_context","payload":{"cwd":null}}`,
		`{"type":"turn_context","payload":{"cwd":"/private"`,
		`{"type":"event_msg","payload":{"type":"thread_settings_applied","thread_settings":{"cwd":false}}}`,
		`{"type":"event_msg","payload":{"type":"thread_settings_applied","thread_settings":null}}`,
	} {
		for _, scan := range []bool{true, false} {
			p := newCodexHistoryParser("s", false, scan, func(agents.HistorySegment) error { return nil })
			p.cwd = "/work"
			if err := p.handleLine([]byte(line), 0); err == nil {
				t.Errorf("scan=%t accepted %s", scan, line)
			}
		}
	}
}

func TestLargeSessionMetaKeepsParent(t *testing.T) {
	meta := strings.Replace(codexMetaLine("child", "parent"), "work/a", strings.Repeat("x", 1<<20), 1)
	path := writeCodexRollout(t, t.TempDir(), "rollout-child.jsonl", meta, 0600)
	id, parent, failed := peekCodexRolloutMeta(path)
	if failed || id != "child" || parent != "parent" {
		t.Fatalf("id=%s parent=%s failed=%v", id, parent, failed)
	}
}

func TestCodexOnlySkipsBrokenRecordsAtEnd(t *testing.T) {
	const prefix = `{"type":"session_meta","payload":{"cwd":"/work"}}` + "\n" +
		`{"type":"event_msg","payload":{"type":"user_message","message":"keep me"}}` + "\n"
	for _, tc := range []struct {
		last string
		ok   bool
	}{
		{`{"type":"event_msg","payload":{"message":"a"`, true},
		{`{"timestamp":"now","ordinal":42,"type":"event_msg","payload":{"type":"user_message","message":"broken`, true},
		{`{"ordinal":3,"type":"response_item","payload":{"type":"message","id":"m","role":"assistant","content":[{"text":"torn`, true},
		{`{"ordinal":3,"type":"response_item","payload":{"type":"function_call","name":"torn`, true},
		{`{"type":"response_item","payload":{"type":"message","content":[` + "\n" + prefix, false},
		{`{"ordinal":null,"type":"event_msg","payload":{"message":"broken`, true},
		{`{"ordinal":"invalid","type":"event_msg","payload":{"message":"broken`, true},
		{`{"ordinal":1,"type":"turn_context","payload":{"cwd":"/private"`, true},
		{"  \t\r\n", true},
		{`{"type":"event_msg","payload":{"message":"session_meta"` + "\n", true},
		{`{"timestamp":"now","type":"event_msg","payload":{"type":"agent_message","message":"session_meta`, true},
		{`{"type":"event_msg","payload":{"message":"a"` + "\n" + prefix, false},
		{`{"type":"event_msg","payload":{"type":"thread_settings_applied","thread_settings":{"cwd":`, true},
		{`{"type":"session_meta","payload":{"message":"a"`, true},
		{`{"type":"turn_context","payload":{"cwd":"/private"`, true},
		{`{"payload":{"message":"a"`, true},
		{`{"timestamp":"2026-12-29T10:00:00Z","type":"event_msg","pay`, true},
		{`{"type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"input_tokens":1`, true},
		{"\x00\x00\x00\x00", true},
		{`{"timestamp":"now","type":"event_msg","pay` + "\n" + prefix, false},
		{`{"timestamp":"now","type":"event_msg","pay` + prefix, false},
		{"\x00\x00\x00\x00\n" + prefix, false},
		{`{"type":"turn_context","payload":{"cwd":3}}`, false},
		{"null", false},
	} {
		path := writeCodexRollout(t, t.TempDir(), "rollout-end.jsonl", prefix+tc.last, 0600)
		for _, scan := range []bool{true, false} {
			got := 0
			err := (Agent{}).ReadHistory(t.Context(), agents.HistoryFile{SessionID: "end", Path: path}, agents.HistoryReadOptions{ScanOnly: scan, IncludeSupplemental: true}, func(seg agents.HistorySegment) error {
				got += seg.RecordCount
				return nil
			})
			if (err == nil) != tc.ok || tc.ok && got != 2 {
				t.Errorf("scan=%t final=%q got=%d err=%v", scan, tc.last, got, err)
			}
		}
	}
}

func TestCodexTornEndReadsLikeTheCompleteLinesBeforeIt(t *testing.T) {
	complete := strings.Join([]string{
		`{"timestamp":"2026-12-01T10:00:00Z","type":"session_meta","payload":{"id":"cut","cwd":"/work"}}`,
		`{"timestamp":"2026-12-01T10:00:01Z","type":"event_msg","payload":{"type":"user_message","message":"keep me"}}`,
		`{"timestamp":"2026-12-01T10:00:02Z","type":"response_item","payload":{"type":"function_call","call_id":"c","name":"exec_command","arguments":"{}"}}`,
		`{"timestamp":"2026-12-01T10:00:03Z","type":"response_item","payload":{"type":"function_call_output","call_id":"c","output":"done"}}`,
	}, "\n") + "\n"
	const next = `{"timestamp":"2026-12-01T10:00:04Z","type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"input_tokens":7,"output_tokens":3}}}}`
	for _, scan := range []bool{true, false} {
		read := func(body string) string {
			path := writeCodexRollout(t, t.TempDir(), "rollout-cut.jsonl", body, 0600)
			b, err := json.Marshal(readCodexShapes(t, agents.HistoryFile{SessionID: "cut", Path: path}, true, scan))
			if err != nil {
				t.Fatal(err)
			}
			return string(b)
		}
		want := read(complete)
		for cut := 1; cut < len(next); cut++ {
			if got := read(complete + next[:cut]); got != want {
				t.Fatalf("scan=%t cut after %q:\n got %s\nwant %s", scan, next[:cut], got, want)
			}
		}
		if read(complete+next) == want {
			t.Fatalf("scan=%t the complete record adds nothing, so the cuts prove nothing", scan)
		}
	}
}

func TestCodexTornMoveWithholdsTheThreadTitle(t *testing.T) {
	const prefix = `{"type":"session_meta","payload":{"cwd":"/work"}}` + "\n" +
		`{"type":"event_msg","payload":{"type":"user_message","message":"keep me"}}` + "\n"
	for torn, withheld := range map[string]bool{
		"": false,
		`{"timestamp":"now","ordinal":4,"type":"response_item","payload":{"type":"function_call","na`:        false,
		`{"timestamp":"now","type":"event_msg","payload":{"type":"token_count","in`:                          false,
		`{"timestamp":"now","type":"turn_context","payload":{"cwd":"/priv`:                                   true,
		`{"timestamp":"now","type":"turn_con`:                                                                true,
		`{"timestamp":"now","type":"event_msg","payload":{"type":"thread_set`:                                true,
		`{"timestamp":"now","type":"event_msg","payload":{"type":"thread_settings_applied","thread_sett`:     true,
		`{"timestamp":"now","type":"response_item","payload":{"ty{"type":"turn_context","payload":{"cwd":"`:  true,
		`{"timestamp":"now","type":"response_item","payload":{"ty{"type":"turn_con`:                          true,
		`{"timestamp":"now","type":"event_msg","payload":{"type":"token_count","in{"timestamp":"now","type"`: true,
		`{"timestamp":"now","type":"response_item","payload":{"timestamp":"now","type":"turn_con`:            true,
		`{"timestamp":"now","type":"event_msg","payload":{"type":"token_count","info":{"timestamp":"now","t`: true,
		"\x00\x00": true,
	} {
		for _, scan := range []bool{true, false} {
			asked := 0
			p := newCodexHistoryParser("s", true, scan, func(agents.HistorySegment) error { return nil })
			p.readTitle = func() (threadTitle, bool) {
				asked++
				return threadTitle{Name: "title"}, true
			}
			if err := p.read(t.Context(), strings.NewReader(prefix+torn), "rollout.jsonl"); err != nil {
				t.Fatal(err)
			}
			if (asked == 0) != withheld {
				t.Errorf("scan=%t title withheld=%t after %q, want %t", scan, asked == 0, torn, withheld)
			}
		}
	}
}

func TestCodexNewSessionMetaDoesNotReuseOrigin(t *testing.T) {
	lines := []string{
		`{"type":"session_meta","payload":{"cwd":"/work","git":{"repository_url":"https://github.com/org/repo","branch":"main"}}}`,
		`{"type":"event_msg","payload":{"type":"user_message","message":"first"}}`,
		`{"type":"session_meta","payload":{"cwd":"/other"}}`,
		`{"type":"event_msg","payload":{"type":"user_message","message":"second"}}`,
	}
	path := writeCodexRollout(t, t.TempDir(), "rollout-meta.jsonl", strings.Join(lines, "\n"), 0600)
	for _, scan := range []bool{true, false} {
		segs := readCodexShapes(t, agents.HistoryFile{SessionID: "meta", Path: path}, true, scan)
		if len(segs) != 2 || segs[0].FallbackRepoURL != "https://github.com/org/repo" || segs[1].FallbackRepoURL != "" || segs[1].FallbackBranch != "" {
			t.Fatalf("scan=%t segs=%+v", scan, segs)
		}
	}
}

func TestCodexSameDirectoryOriginChangeEndsSegment(t *testing.T) {
	for _, scan := range []bool{true, false} {
		var segs []agents.HistorySegment
		p := newCodexHistoryParser("meta", true, scan, func(seg agents.HistorySegment) error {
			segs = append(segs, seg)
			return nil
		})
		p.readTitle = func() (threadTitle, bool) {
			t.Error("read shared title across origins")
			return threadTitle{}, false
		}
		for _, line := range []string{
			`{"type":"session_meta","payload":{"cwd":"/work","git":{"repository_url":"https://github.com/org/private","branch":"old"}}}`,
			`{"type":"event_msg","payload":{"type":"user_message","message":"private"}}`,
			`{"type":"response_item","payload":{"type":"function_call","call_id":"c","name":"exec","arguments":"hidden"}}`,
			`{"type":"compacted","payload":{}}`,
			`{"type":"session_meta","payload":{"cwd":"/work"}}`,
			`{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"CommandExecution","id":"c","command":["hidden"]}}}`,
			`{"type":"response_item","payload":{"type":"function_call_output","call_id":"c","output":"private-result"}}`,
			`{"type":"event_msg","payload":{"type":"user_message","message":"allowed"}}`,
		} {
			if err := p.handleLine([]byte(line), 0); err != nil {
				t.Fatal(err)
			}
		}
		if err := p.finish(); err != nil {
			t.Fatal(err)
		}
		if len(segs) != 2 || segs[0].FallbackRepoURL != "https://github.com/org/private" || segs[0].FallbackBranch != "old" ||
			segs[0].RecordCount != 3 || segs[1].FallbackRepoURL != "" || segs[1].FallbackBranch != "" || segs[1].RecordCount != 2 {
			t.Fatalf("scan=%v segments=%+v", scan, segs)
		}
	}
}

func TestCodexSubagentIdentityStaysInOneCheckout(t *testing.T) {
	for _, scan := range []bool{true, false} {
		for _, update := range []string{
			codexMetaLine("child", ""),
			codexMetaLine("child", "another"),
			`{"type":"turn_context","payload":{"cwd":"/work/b"}}`,
			strings.Replace(codexMetaLine("child", "parent"), `"source"`, `"git":{"repository_url":"https://github.com/org/repo"},"source"`, 1),
		} {
			p := newCodexHistoryParser("child", false, scan, func(agents.HistorySegment) error { return nil })
			for range 2 {
				if err := p.handleLine([]byte(codexMetaLine("child", "parent")), 0); err != nil {
					t.Fatal(err)
				}
			}
			if err := p.handleLine([]byte(update), 0); err == nil {
				t.Errorf("scan=%t allowed mixed subagent context %s", scan, update)
			}
		}
	}
}

func TestCodexOptionalSpawnFieldsCannotHideParent(t *testing.T) {
	for _, field := range []string{`"depth":"1"`, `"agent_path":true`, `"agent_nickname":{}`} {
		line := `{"type":"session_meta","payload":{"id":"child","cwd":"/private","source":{"subagent":{"thread_spawn":{"parent_thread_id":"parent",` + field + `}}}}}`
		path := writeCodexRollout(t, t.TempDir(), "rollout-child.jsonl", line, 0600)
		_, parent, failed := peekCodexRolloutMeta(path)
		if failed || parent != "parent" {
			t.Fatalf("discovery lost parent with %s", field)
		}
		for _, scan := range []bool{true, false} {
			p := newCodexHistoryParser("child", false, scan, func(agents.HistorySegment) error { return nil })
			if err := p.handleLine([]byte(line), 0); err != nil || p.parentSessionID != parent {
				t.Fatalf("scan=%t field=%s parent=%q err=%v", scan, field, p.parentSessionID, err)
			}
			if err := p.handleLine([]byte(codexMetaLine("child", "")), 0); err == nil {
				t.Fatalf("scan=%t allowed parent change with %s", scan, field)
			}
		}
	}
}
