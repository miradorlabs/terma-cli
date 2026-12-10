package claude

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

const (
	claudeNHSID   = "66666666-6666-4666-8666-666666666666"
	claudeNHOrig  = "77777777-7777-4777-8777-777777777777"
	claudeNHCave  = "<local-command-caveat>The command below was run directly in Claude Code. Do not respond to it unless the user asks you to.</local-command-caveat>"
	claudeNHModel = "<command-name>/model</command-name>\n            <command-message>model</command-message>\n            <command-args></command-args>"
)

type claudeNH struct {
	lines []string
	n     int
}

func claudeNHJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}

func (b *claudeNH) line(typ, extra, message string) {
	b.n++
	msg := ""
	if message != "" {
		msg = `,"message":` + message
	}
	b.lines = append(b.lines, fmt.Sprintf(`{"type":%q,"uuid":"u%d","sessionId":%q,"cwd":"/work/a","timestamp":"2026-10-01T10:%02d:00Z"%s%s}`, typ, b.n, claudeNHSID, b.n, extra, msg))
}

func (b *claudeNH) user(extra string, content any) {
	b.line("user", extra, `{"role":"user","content":`+claudeNHJSON(content)+`}`)
}

func (b *claudeNH) meta(content any) { b.user(`,"isMeta":true`, content) }

func (b *claudeNH) reply(extra string) {
	b.line("assistant", fmt.Sprintf(`,"requestId":"req_%d"%s`, b.n+1, extra), fmt.Sprintf(`{"id":"m%d","role":"assistant","model":"claude-opus-5-5","stop_reason":"end_turn","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":10,"output_tokens":2}}`, b.n+1))
}

func (b *claudeNH) copied() { b.reply(`,"requestSessionId":"` + claudeNHOrig + `"`) }

func claudeNHBlocks(texts ...string) []any {
	var out []any
	for _, t := range texts {
		out = append(out, map[string]any{"type": "text", "text": t})
	}
	return out
}

func claudeNHWrite(t *testing.T, lines []string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), claudeNHSID+".jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func claudeNHHistory(t *testing.T, lines []string) ([]string, []string, map[string]int) {
	t.Helper()
	var prompts, skills []string
	counts := map[string]int{}
	err := (Agent{}).ReadHistory(context.Background(), agents.HistoryFile{SourceSystem: "claude", SessionID: claudeNHSID, Path: claudeNHWrite(t, lines)},
		agents.HistoryReadOptions{IncludeSupplemental: true}, func(seg agents.HistorySegment) error {
			for _, rl := range seg.NativeLogs.GetResourceLogs() {
				for _, sl := range rl.GetScopeLogs() {
					for _, lr := range sl.GetLogRecords() {
						name := kvStr(lr.GetAttributes(), "event.name")
						counts[name]++
						if name == "user_prompt" {
							prompts = append(prompts, kvStr(lr.GetAttributes(), "prompt"))
						}
					}
				}
			}
			for _, rl := range seg.SupplementalLogs.GetResourceLogs() {
				for _, sl := range rl.GetScopeLogs() {
					for _, lr := range sl.GetLogRecords() {
						if lr.GetEventName() == semconv.TermaSkillLoadedEvent {
							skills = append(skills, kvStr(lr.GetAttributes(), semconv.TermaSkillNameKey))
						}
					}
				}
			}
			return nil
		})
	if err != nil {
		t.Fatal(err)
	}
	return prompts, skills, counts
}

func claudeNHLive(t *testing.T, lines []string, split int) ([]string, callResponseState) {
	t.Helper()
	var st callResponseState
	var skills []string
	path := claudeNHWrite(t, lines[:split])
	for _, upto := range []int{split, len(lines)} {
		if err := os.WriteFile(path, []byte(strings.Join(lines[:upto], "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		scan, err := scanClaudeTranscript(path, claudeNHSID, &st, false)
		if err != nil {
			t.Fatal(err)
		}
		for _, sk := range scan.Skills {
			skills = append(skills, sk.Name)
		}
		saved, err := json.Marshal(st)
		if err != nil {
			t.Fatal(err)
		}
		st = callResponseState{}
		if err := json.Unmarshal(saved, &st); err != nil {
			t.Fatal(err)
		}
	}
	return skills, st
}

func claudeNHExpect(t *testing.T, b *claudeNH, wantPrompts, wantSkills []string) {
	t.Helper()
	prompts, skills, _ := claudeNHHistory(t, b.lines)
	if !slices.Equal(prompts, wantPrompts) {
		t.Errorf("history prompts = %q, want %q", prompts, wantPrompts)
	}
	if !slices.Equal(skills, wantSkills) {
		t.Errorf("history skills = %q, want %q", skills, wantSkills)
	}
	for split := 1; split <= len(b.lines); split++ {
		if live, _ := claudeNHLive(t, b.lines, split); !slices.Equal(live, wantSkills) {
			t.Errorf("live skills split at %d = %q, want %q", split, live, wantSkills)
		}
	}
}

func TestClaudeNonHumanQA75ProbeUploadsOnePrompt(t *testing.T) {
	b := &claudeNH{}
	b.meta(claudeNHCave)
	b.user("", claudeNHModel)
	b.user("", "<local-command-stdout>Set model to opus</local-command-stdout>")
	b.user("", "real question")
	b.user("", "[Request interrupted by user]")
	b.reply("")
	claudeNHExpect(t, b, []string{"real question"}, nil)
}

func TestClaudePromptClassifierMatrix(t *testing.T) {
	long := strings.Repeat("a", 129)
	for _, tc := range []struct {
		text    string
		caveat  bool
		kind    claudeUserTextKind
		display string
		cmd     string
	}{
		{"<command-name>/review</command-name>\n<command-message>review</command-message>\n<command-args>123</command-args>", false, claudeUserCustomCommand, "/review 123", "review"},
		{"<command-message>review</command-message>\n<command-name>/review</command-name>\n<command-args>123</command-args>", false, claudeUserCustomCommand, "/review 123", "review"},
		{"  <command-name>/review</command-name>\n      <command-message>review</command-message>\n      <command-args>   </command-args>  ", false, claudeUserCustomCommand, "/review", "review"},
		{"<command-name>/review</command-name>", false, claudeUserCustomCommand, "/review", "review"},
		{"<command-name>/review</command-name><command-args>line one\nline two</command-args>", false, claudeUserCustomCommand, "/review line one\nline two", "review"},
		{"<command-name>/review</command-name><command-args>see <b>this</b></command-args>", false, claudeUserCustomCommand, "/review see <b>this</b>", "review"},
		{"<command-name>/review</command-name><command-args>compare </command-args> with <command-name></command-args>", false, claudeUserCustomCommand, "/review compare </command-args> with <command-name>", "review"},
		{"<command-name>/model</command-name><command-args></command-args> then <command-name>/review</command-name><command-args>123</command-args>", false, claudeUserPrompt, "<command-name>/model</command-name><command-args></command-args> then <command-name>/review</command-name><command-args>123</command-args>", ""},
		{"<command-name>/review</command-name><command-args>a</command-args><command-args>b</command-args>", false, claudeUserPrompt, "<command-name>/review</command-name><command-args>a</command-args><command-args>b</command-args>", ""},
		{"<command-name>/review</command-name><command-message>a</command-message><command-message>b</command-message>", false, claudeUserPrompt, "<command-name>/review</command-name><command-message>a</command-message><command-message>b</command-message>", ""},
		{"<command-args>x</command-args><command-name>/review</command-name>", false, claudeUserPrompt, "<command-args>x</command-args><command-name>/review</command-name>", ""},
		{"<command-name>/review</command-name> trailing", false, claudeUserPrompt, "<command-name>/review</command-name> trailing", ""},
		{"<command-name>/mirador:council</command-name><command-args>go</command-args>", false, claudeUserCustomCommand, "/mirador:council go", "mirador:council"},
		{"<command-name>/claude-api</command-name>", false, claudeUserCustomCommand, "/claude-api", "claude-api"},
		{"<command-message>docs:lookup (MCP)</command-message>\n<command-name>/docs:lookup (MCP)</command-name>\n<command-args>topic</command-args>", false, claudeUserCustomCommand, "/docs:lookup topic", "docs:lookup"},
		{"<command-message>docs:lookup (MCP)</command-message>\n<command-name>/docs:lookup (MCP)</command-name>", true, claudeUserBuiltinCommand, "", ""},
		{"<command-name>/docs:lookup  (MCP)</command-name>", false, claudeUserPrompt, "<command-name>/docs:lookup  (MCP)</command-name>", ""},
		{"<command-name>//</command-name>", false, claudeUserPrompt, "<command-name>//</command-name>", ""},
		{"<command-name>.</command-name>", false, claudeUserPrompt, "<command-name>.</command-name>", ""},
		{"<command-name>..</command-name>", false, claudeUserPrompt, "<command-name>..</command-name>", ""},
		{"<command-name>/foo/</command-name>", false, claudeUserPrompt, "<command-name>/foo/</command-name>", ""},
		{"<command-name>/foo bar</command-name>", false, claudeUserPrompt, "<command-name>/foo bar</command-name>", ""},
		{"<command-name>/" + long + "</command-name>", false, claudeUserPrompt, "<command-name>/" + long + "</command-name>", ""},
		{"<command-name>/compact</command-name>", false, claudeUserBuiltinCommand, "", ""},
		{"<command-name>/login</command-name>", false, claudeUserBuiltinCommand, "", ""},
		{"<command-name>/clear</command-name>", false, claudeUserBuiltinCommand, "", ""},
		{claudeNHModel, false, claudeUserBuiltinCommand, "", ""},
		{"<command-name>/effort</command-name>", false, claudeUserBuiltinCommand, "", ""},
		{"<command-name>/reload-plugins</command-name>", false, claudeUserBuiltinCommand, "", ""},
		{"<command-name>/btw</command-name><command-args>note</command-args>", false, claudeUserBuiltinCommand, "", ""},
		{"<command-name>/sandbox</command-name>", false, claudeUserCustomCommand, "/sandbox", "sandbox"},
		{"<command-name>/sandbox</command-name>", true, claudeUserBuiltinCommand, "", ""},
		{"plain words", true, claudeUserPrompt, "plain words", ""},
		{"<local-command-stdout>ok</local-command-stdout>", false, claudeUserSkip, "", ""},
		{"<local-command-stderr>bad</local-command-stderr>", false, claudeUserSkip, "", ""},
		{claudeNHCave, false, claudeUserSkip, "", ""},
		{"<bash-stdout>out</bash-stdout><bash-stderr></bash-stderr>", false, claudeUserSkip, "", ""},
		{"<bash-stderr>err</bash-stderr>", false, claudeUserSkip, "", ""},
		{"<bash-exit-code>1</bash-exit-code>", false, claudeUserSkip, "", ""},
		{"<bash-stdout>+</bash-stdout>\n+<bash-stdout>x</bash-stdout></bash-stdout>", false, claudeUserSkip, "", ""},
		{"<local-command-stdout>a</local-command-stdout> diff </local-command-stdout><local-command-stdout></local-command-stdout>", false, claudeUserSkip, "", ""},
		{"Why did <local-command-stdout>ok</local-command-stdout> appear?", false, claudeUserPrompt, "Why did <local-command-stdout>ok</local-command-stdout> appear?", ""},
		{"<local-command-stdout>ok</local-command-stdout> why?", false, claudeUserPrompt, "<local-command-stdout>ok</local-command-stdout> why?", ""},
		{"<bash-input>ls</bash-input>", false, claudeUserPrompt, "<bash-input>ls</bash-input>", ""},
		{"[Request interrupted by user]", false, claudeUserSkip, "", ""},
		{" [Request interrupted by user for tool use]\n", false, claudeUserSkip, "", ""},
		{"[Request interrupted: the session ended before this agent finished. Nobody asked it to stop.]", false, claudeUserSkip, "", ""},
		{"[This turn ended before it finished.]", false, claudeUserSkip, "", ""},
		{"[Request interrupted: please investigate]", false, claudeUserPrompt, "[Request interrupted: please investigate]", ""},
		{"I saw [Request interrupted by user] earlier", false, claudeUserPrompt, "I saw [Request interrupted by user] earlier", ""},
		{"<task-notification>done</task-notification>", false, claudeUserPrompt, "<task-notification>done</task-notification>", ""},
	} {
		kind, display, cmd := classifyClaudeUserText(tc.text, tc.caveat)
		if kind != tc.kind || display != tc.display || cmd != tc.cmd {
			t.Errorf("classify(%q, caveat=%v) = (%d, %q, %q), want (%d, %q, %q)", tc.text, tc.caveat, kind, display, cmd, tc.kind, tc.display, tc.cmd)
		}
	}
}

func TestClaudePromptRowsSkillsAndCommandPrecedence(t *testing.T) {
	row := classifyClaudeUserBlocks([]claudeContentBlock{
		{Type: "text", Text: "<skill-format>true</skill-format>"},
		{Type: "text", Text: "<command-name>review</command-name>"},
	}, false)
	if !slices.Equal(row.skills, []string{"review"}) {
		t.Errorf("cross-block skills = %q, want [review]", row.skills)
	}
	row = classifyClaudeUserBlocks([]claudeContentBlock{
		{Type: "text", Text: "<command-name>/first</command-name>"},
		{Type: "text", Text: "<command-name>/second</command-name>"},
		{Type: "text", Text: "<local-command-stdout>\nskill://private/SKILL.md\n</local-command-stdout>"},
		{Type: "text", Text: "<command-name>/compact</command-name>"},
	}, false)
	if row.cmdName != "first" || row.displayText != "/first\n/second" || !row.sawBuiltin || len(row.skills) != 0 {
		t.Errorf("multi-block row = %+v, want first command, both shown, builtin seen, no skills", row)
	}
	if row := classifyClaudeUserBlocks([]claudeContentBlock{{Type: "text", Text: "<command-name>/skill:review</command-name>"}}, false); len(row.skills) != 0 {
		t.Errorf("/skill:review command skills = %q, want none", row.skills)
	}
	if row := classifyClaudeUserBlocks([]claudeContentBlock{{Type: "text", Text: "<command-name>/review</command-name><command-args>\nskill://review/SKILL.md</command-args>"}}, false); !slices.Equal(row.skills, []string{"review"}) {
		t.Errorf("multiline skill uri in args = %q, want [review]", row.skills)
	}
}

func TestClaudeNonHumanCaveatLifecycle(t *testing.T) {
	custom := "<command-message>my-thing</command-message>\n<command-name>/my-thing</command-name>"
	baseDir := claudeNHBlocks("Base directory for this skill: /home/u/.claude/skills/my-thing\n\n# Skill")
	for _, tc := range []struct {
		name    string
		breaker func(b *claudeNH)
	}{
		{"adjacent", nil},
		{"meta stdout", func(b *claudeNH) { b.meta("<local-command-stdout>x</local-command-stdout>") }},
		{"system reminder", func(b *claudeNH) { b.user(`,"isVisibleInTranscriptOnly":true`, "<system-reminder>r</system-reminder>") }},
		{"system row", func(b *claudeNH) { b.line("system", `,"subtype":"informational"`, "") }},
		{"empty message", func(b *claudeNH) { b.line("user", "", "") }},
		{"non-text content", func(b *claudeNH) { b.line("user", "", `{"role":"user","content":42}`) }},
		{"synthetic assistant", func(b *claudeNH) {
			b.line("assistant", "", `{"id":"s","role":"assistant","model":"<synthetic>","content":[{"type":"text","text":"No response requested."}]}`)
		}},
		{"copied line", func(b *claudeNH) {
			b.lines = append(b.lines, `{"type":"user","uuid":"cx","sessionId":"`+claudeNHOrig+`","cwd":"/work/a","timestamp":"2026-10-01T09:00:00Z","message":{"role":"user","content":"copied"}}`)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := &claudeNH{}
			b.meta(claudeNHCave)
			if tc.breaker != nil {
				tc.breaker(b)
			}
			b.user("", custom)
			b.meta(baseDir)
			b.reply("")
			if tc.breaker == nil {
				claudeNHExpect(t, b, nil, nil)
				return
			}
			claudeNHExpect(t, b, []string{"/my-thing"}, []string{"my-thing"})
		})
	}
	t.Run("caveat not meta", func(t *testing.T) {
		b := &claudeNH{}
		b.user("", claudeNHCave)
		b.user("", custom)
		b.meta(baseDir)
		b.reply("")
		claudeNHExpect(t, b, []string{"/my-thing"}, []string{"my-thing"})
	})
	t.Run("unlisted builtins after caveat", func(t *testing.T) {
		b := &claudeNH{}
		for _, name := range []string{"sandbox", "color", "plan"} {
			b.meta(claudeNHCave)
			b.user("", "<command-name>/"+name+"</command-name>\n            <command-message>"+name+"</command-message>\n            <command-args></command-args>")
		}
		b.user("", "after")
		b.reply("")
		claudeNHExpect(t, b, []string{"after"}, nil)
	})
}

func TestClaudeNonHumanCustomCommandsKeepSkills(t *testing.T) {
	b := &claudeNH{}
	b.user("", "<command-message>my-skill</command-message>\n<command-name>/my-skill</command-name>\n<command-args>args</command-args>")
	b.meta(claudeNHBlocks("Base directory for this skill: /home/u/.claude/skills/my-skill\n\n# My Skill"))
	b.reply("")
	b.user("", "<command-message>myplugin:effort</command-message>\n<command-name>/myplugin:effort</command-name>")
	b.meta(claudeNHBlocks("Base directory for this skill: /home/u/.claude/plugins/myplugin/skills/effort\n\n# Effort"))
	b.reply("")
	b.user("", "<command-name>/effort</command-name>\n<command-args>high</command-args>")
	b.user("", "<task-notification>agent done</task-notification>")
	b.reply("")
	claudeNHExpect(t, b, []string{"/my-skill args", "/myplugin:effort", "<task-notification>agent done</task-notification>"}, []string{"my-skill", "myplugin:effort"})
}

func TestClaudeNonHumanOutputNeverLoadsSkills(t *testing.T) {
	leak := func(tag string) string { return "<" + tag + ">\nskill://private/SKILL.md\n</" + tag + ">" }
	b := &claudeNH{}
	b.user("", leak("local-command-stdout"))
	b.user("", leak("bash-stdout"))
	b.meta(leak("local-command-stdout"))
	b.user(`,"isVisibleInTranscriptOnly":true`, leak("bash-stdout"))
	b.meta(claudeNHBlocks("ordinary", leak("bash-stdout")))
	b.user(`,"isVisibleInTranscriptOnly":true`, claudeNHBlocks("skill://kept/SKILL.md", leak("local-command-stdout")))
	b.user("", claudeNHBlocks("question", leak("bash-stdout")))
	b.reply("")
	claudeNHExpect(t, b, []string{"question"}, []string{"kept"})
}

func TestClaudeNonHumanInterruptKeepsToolResultAndOpenCall(t *testing.T) {
	b := &claudeNH{}
	b.user("", "go")
	b.line("assistant", `,"requestId":"req_1"`, `{"id":"m1","role":"assistant","model":"claude-opus-5-5","content":[{"type":"tool_use","id":"tu1","name":"Bash","input":{"command":"ls"}}],"usage":{"input_tokens":10,"output_tokens":3}}`)
	b.user("", []any{map[string]any{"type": "tool_result", "tool_use_id": "tu1", "content": "out"}, map[string]any{"type": "text", "text": "[Request interrupted by user for tool use]"}})
	b.line("assistant", `,"requestId":"req_1"`, `{"id":"m1","role":"assistant","model":"claude-opus-5-5","stop_reason":"end_turn","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":10,"output_tokens":9}}`)
	for _, m := range claudeInterruptMarkers {
		b.user("", m)
		b.user("", claudeNHBlocks(m))
	}
	b.user("", "[Request interrupted: please investigate]")
	b.reply("")
	prompts, _, counts := claudeNHHistory(t, b.lines)
	if !slices.Equal(prompts, []string{"go", "[Request interrupted: please investigate]"}) {
		t.Errorf("prompts = %q", prompts)
	}
	if counts["tool_result"] != 1 || counts["api_request"] != 2 {
		t.Errorf("event counts = %v, want one tool_result and two api_request (the interrupted call stays one call)", counts)
	}
}

func TestClaudeNonHumanRawByteAccounting(t *testing.T) {
	custom := "<command-message>r</command-message>\n<command-name>/r</command-name>\n<command-args>x</command-args>"
	for _, tc := range []struct {
		name    string
		content any
		want    int64
	}{
		{"two blocks", claudeNHBlocks("a", "b"), 2},
		{"custom command", custom, int64(len(custom))},
		{"stdout", "<local-command-stdout>ok</local-command-stdout>", int64(len("<local-command-stdout>ok</local-command-stdout>"))},
		{"interrupt", "[Request interrupted by user]", int64(len("[Request interrupted by user]"))},
		{"builtin", claudeNHModel, int64(len(claudeNHModel))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := &claudeNH{}
			b.user("", tc.content)
			p := newClaudeHistoryParser(claudeNHSID, func(agents.HistorySegment) error { return nil })
			if err := p.handleLine([]byte(b.lines[0]), ""); err != nil {
				t.Fatal(err)
			}
			if got := p.bytes.Snapshot("").MessagesBytes; got != tc.want {
				t.Errorf("history messages bytes = %d, want %d", got, tc.want)
			}
			if _, st := claudeNHLive(t, b.lines, 1); st.Bytes.MessagesBytes != tc.want {
				t.Errorf("live messages bytes = %d, want %d", st.Bytes.MessagesBytes, tc.want)
			}
		})
	}
}

func TestClaudeUnmarkedForkNonHumanRows(t *testing.T) {
	initMeta := claudeNHBlocks("Please analyze this codebase\nskill://init-skill/SKILL.md")
	copiedSkill := func(b *claudeNH) {
		b.user("", "<command-message>copied-one</command-message>\n<command-name>/copied-one</command-name>")
		b.meta(claudeNHBlocks("Base directory for this skill: /home/u/.claude/skills/copied-one\n\n# Copied"))
	}
	for _, tc := range []struct {
		name    string
		build   func(b *claudeNH)
		prompts []string
		skills  []string
	}{
		{"native prompt survives noise", func(b *claudeNH) {
			b.user("", "<command-message>native</command-message>\n<command-name>/native</command-name>")
			b.meta(claudeNHBlocks("Base directory for this skill: /home/u/.claude/skills/native\n\n# Native"))
			b.user("", "<local-command-stdout>x</local-command-stdout>")
			b.user("", "<bash-stdout>y</bash-stdout><bash-stderr></bash-stderr>")
			b.user("", "[Request interrupted by user]")
			b.reply("")
		}, []string{"/native"}, []string{"native"}},
		{"copied tail then builtin at EOF", func(b *claudeNH) {
			copiedSkill(b)
			b.user("", claudeNHModel)
		}, nil, nil},
		{"copied tail then native init", func(b *claudeNH) {
			copiedSkill(b)
			b.user("", "<command-name>/init</command-name>\n<command-message>init</command-message>\n<command-args></command-args>")
			b.meta(initMeta)
			b.reply("")
		}, nil, []string{"init-skill"}},
		{"native init", func(b *claudeNH) {
			b.user("", "<command-name>/init</command-name>\n<command-message>init</command-message>\n<command-args></command-args>")
			b.meta(initMeta)
			b.reply("")
		}, nil, []string{"init-skill"}},
		{"inline subagent builtin", func(b *claudeNH) {
			b.user("", "NATIVE")
			b.meta(claudeNHCave)
			b.user(`,"agentId":"x1"`, claudeNHModel)
			b.user(`,"agentId":"x1"`, "<command-name>/sub-cmd</command-name>")
			b.reply("")
		}, []string{"NATIVE"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := &claudeNH{}
			b.copied()
			tc.build(b)
			claudeNHExpect(t, b, tc.prompts, tc.skills)
		})
	}
	t.Run("inline subagent leaves main live state", func(t *testing.T) {
		b := &claudeNH{}
		b.copied()
		b.user("", "<command-message>main</command-message>\n<command-name>/main</command-name>")
		b.meta(claudeNHCave)
		b.line("assistant", `,"agentId":"x1","requestId":"req_sub"`, `{"id":"ms","role":"assistant","content":[{"type":"text","text":"sub"}]}`)
		b.user(`,"agentId":"x1"`, "<command-name>/sub-cmd</command-name>")
		b.user(`,"agentId":"x1"`, claudeNHModel)
		b.user(`,"agentId":"x1","isMeta":true`, "skill://sub-skill/SKILL.md")
		_, st := claudeNHLive(t, b.lines, 4)
		if !st.AfterCaveat || st.PendingCmd != "main" || st.HeldPrompts != 1 || len(st.HeldSkills) != 0 {
			t.Errorf("main live state after inline subagent rows = caveat %v, pending %q, held %d, skills %v", st.AfterCaveat, st.PendingCmd, st.HeldPrompts, st.HeldSkills)
		}
	})
}

func TestClaudeNonHumanKeepsTurnIDsAndCountsInterruptBytesOnce(t *testing.T) {
	const interrupt = "[Request interrupted by user for tool use]"
	b := &claudeNH{}
	b.user(`,"promptId":"p-init"`, "<command-name>/init</command-name>\n<command-message>init</command-message>\n<command-args></command-args>")
	b.meta("Please analyze this codebase")
	b.reply("")
	b.user(`,"promptId":"p-img"`, []any{map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/png", "data": "AA=="}}})
	b.reply("")
	b.user(`,"promptId":"p-compact"`, "<command-name>/compact</command-name>\n<command-message>compact</command-message>\n<command-args></command-args>")
	b.line("system", `,"subtype":"compact_boundary","compactMetadata":{"trigger":"manual","preTokens":100,"postTokens":10}`, "")
	b.user(`,"promptId":"p-go"`, "go")
	b.line("assistant", `,"requestId":"req_x"`, `{"id":"mx","role":"assistant","model":"claude-opus-5-5","content":[{"type":"tool_use","id":"tux","name":"Bash","input":{"command":"ls"}}],"usage":{"input_tokens":10,"output_tokens":1}}`)
	b.user(`,"promptId":"p-go"`, []any{map[string]any{"type": "tool_result", "tool_use_id": "tux", "content": "out"}, map[string]any{"type": "text", "text": interrupt}})
	b.line("assistant", `,"requestId":"req_x"`, `{"id":"mx","role":"assistant","model":"claude-opus-5-5","stop_reason":"end_turn","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":10,"output_tokens":2}}`)
	b.user(`,"promptId":"p-next"`, "next")
	b.line("assistant", `,"requestId":"req_y"`, `{"id":"my","role":"assistant","model":"claude-opus-5-5","stop_reason":"end_turn","content":[{"type":"text","text":"done"}],"usage":{"input_tokens":10,"output_tokens":2}}`)
	turns := map[string]string{}
	msgBytes := map[string]int64{}
	var compactTurns []string
	err := (Agent{}).ReadHistory(context.Background(), agents.HistoryFile{SourceSystem: "claude", SessionID: claudeNHSID, Path: claudeNHWrite(t, b.lines)},
		agents.HistoryReadOptions{IncludeSupplemental: true}, func(seg agents.HistorySegment) error {
			for _, rl := range seg.NativeLogs.GetResourceLogs() {
				for _, sl := range rl.GetScopeLogs() {
					for _, lr := range sl.GetLogRecords() {
						if a := lr.GetAttributes(); kvStr(a, "event.name") == "api_request" {
							turns[kvStr(a, "request_id")] = kvStr(a, "prompt.id")
							msgBytes[kvStr(a, "request_id")] = kvInt(a, semconv.TermaContextBreakdownMessagesBytesKey)
						}
					}
				}
			}
			for _, rl := range seg.SupplementalLogs.GetResourceLogs() {
				for _, sl := range rl.GetScopeLogs() {
					for _, lr := range sl.GetLogRecords() {
						if lr.GetEventName() == semconv.TermaCompactionEvent {
							compactTurns = append(compactTurns, kvStr(lr.GetAttributes(), semconv.TermaTurnIDKey))
						}
					}
				}
			}
			return nil
		})
	if err != nil {
		t.Fatal(err)
	}
	if turns["req_3"] != "p-init" || turns["req_5"] != "p-img" || turns["req_x"] != "p-go" || turns["req_y"] != "p-next" {
		t.Errorf("api_request turn ids = %v", turns)
	}
	if !slices.Equal(compactTurns, []string{"p-compact"}) {
		t.Errorf("compaction turn ids = %q, want [p-compact]", compactTurns)
	}
	if got := msgBytes["req_x"]; got != int64(len("go")) {
		t.Errorf("interrupted call messages bytes = %d, want %d (only the prompt after the compaction)", got, len("go"))
	}
	if got, want := msgBytes["req_y"]-msgBytes["req_x"], int64(len(interrupt)+len("ok")+len("next")); got != want {
		t.Errorf("messages bytes between the interrupted call and the next one = %d, want %d (interrupt counted once, on the next request)", got, want)
	}
}

func TestClaudeNonHumanLocalOnlySessionUploadsNothing(t *testing.T) {
	b := &claudeNH{}
	b.meta(claudeNHCave)
	b.user("", "<command-name>/clear</command-name>\n            <command-message>clear</command-message>\n            <command-args></command-args>")
	b.user("", "<local-command-stdout></local-command-stdout>")
	_, segs := readClaudeTestEvents(t, agents.HistoryFile{SourceSystem: "claude", SessionID: claudeNHSID, Path: claudeNHWrite(t, b.lines)})
	if len(segs) != 0 {
		t.Errorf("segments = %d, want none for a session with only a local command", len(segs))
	}
	b.user("", "real question")
	b.reply("")
	events, segs := readClaudeTestEvents(t, agents.HistoryFile{SourceSystem: "claude", SessionID: claudeNHSID, Path: claudeNHWrite(t, b.lines)})
	if counts := countClaudeEvents(events, ""); len(segs) != 1 || counts["user_prompt"] != 1 {
		t.Errorf("with a real prompt added: segments = %d, events = %v, want one segment with one user_prompt", len(segs), counts)
	}
}
