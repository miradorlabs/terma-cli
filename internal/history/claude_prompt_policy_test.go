package history

import (
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/semconv"
)

func TestClaudeNonHumanPromptsFollowEveryPolicy(t *testing.T) {
	_, srcs := historySources(t)
	var e *confEnv
	for _, src := range srcs {
		if src.Name() == "claude" {
			e = newConfEnv(t, src, conformanceDrivers()["claude"])
		}
	}
	if e == nil {
		t.Fatal("no claude history source")
	}
	id := confID("NH", 1)
	repo := e.repoA
	leak := func(tag string) string { return "<" + tag + ">\nskill://CNRYLEAK/SKILL.md\n</" + tag + ">" }
	meta := claudeConfLine{"isMeta": true}
	visible := claudeConfLine{"isVisibleInTranscriptOnly": true}
	e.write(claudeConfPath(e, "NH", id)+".jsonl", confLines(
		claudeConfUser(id, repo, "2026-11-27T10:00:00Z", "<command-message>CNRYGENUINE</command-message>\n<command-name>/CNRYGENUINE</command-name>\n<command-args>now</command-args>"),
		claudeConfUser(id, repo, "2026-11-27T10:00:01Z", claudeConfText("Base directory for this skill: /home/u/.claude/skills/CNRYGENUINE\n\n# Skill"), meta),
		claudeConfUser(id, repo, "2026-11-27T10:00:02Z", leak("bash-stdout")),
		claudeConfUser(id, repo, "2026-11-27T10:00:03Z", leak("local-command-stdout"), meta),
		claudeConfUser(id, repo, "2026-11-27T10:00:04Z", leak("bash-stdout"), visible),
		claudeConfUser(id, repo, "2026-11-27T10:00:05Z", []any{map[string]any{"type": "text", "text": "ordinary"}, map[string]any{"type": "text", "text": leak("bash-stdout")}}, meta),
		claudeConfUser(id, repo, "2026-11-27T10:00:06Z", []any{map[string]any{"type": "text", "text": "ordinary"}, map[string]any{"type": "text", "text": leak("local-command-stdout")}}, visible),
		claudeConfUser(id, repo, "2026-11-27T10:00:07Z", "CNRYHUMAN"),
		claudeConfUser(id, repo, "2026-11-27T10:00:08Z", "[Request interrupted by user]"),
		claudeConfAssistant(id, repo, "2026-11-27T10:00:09Z", "req-nh", "end_turn", 5, claudeConfText("ok")),
	))
	for _, m := range confModes {
		t.Run(m.name, func(t *testing.T) {
			e.stateDir = t.TempDir()
			c := e.upload(singleProjectRoutingState(e.now, "acc1", "org-a", "project-a", "github.com/org-a/app", m.prompts, m.tools), []string{"claude"})
			raw := c.raw("")
			if strings.Contains(raw, "CNRYLEAK") {
				t.Errorf("local or bash output reached the upload")
			}
			if got := strings.Contains(raw, "CNRYGENUINE"); got != m.prompts {
				t.Errorf("genuine command skill uploaded = %v, want %v", got, m.prompts)
			}
			prompts, skills := 0, 0
			for _, r := range c.records() {
				for _, kv := range r.attrs {
					switch {
					case kv.GetKey() == "event.name" && kv.GetValue().GetStringValue() == "user_prompt":
						prompts++
					case kv.GetKey() == semconv.TermaSkillNameKey && kv.GetValue().GetStringValue() == "CNRYGENUINE":
						skills++
					}
				}
			}
			if prompts != 2 {
				t.Errorf("user_prompt records = %d, want 2", prompts)
			}
			if want := map[bool]int{true: 1, false: 0}[m.prompts]; skills != want {
				t.Errorf("genuine skill records = %d, want %d", skills, want)
			}
		})
	}
}
