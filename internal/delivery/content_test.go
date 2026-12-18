package delivery

import (
	"slices"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/semconv"
)

func TestSessionLogEventsFollowTheContentMatrix(t *testing.T) {
	type want struct {
		keep  bool
		strip []string
	}
	userText := []string{semconv.TermaMessageTextKey, semconv.TermaMessageTruncatedKey}
	args := []string{semconv.GenAIToolCallArgumentsKey, semconv.TermaSkillNameKey}
	nudgeText := []string{semconv.TermaNudgeTextKey}
	skillName := []string{semconv.TermaSkillNameKey}
	kept := want{keep: true}
	policies := []struct {
		name           string
		prompts, tools bool
		consented      bool
	}{
		{"metadata_only", false, false, true},
		{"prompts_only", true, false, true},
		{"tools_only", false, true, true},
		{"full", true, true, true},
		{"unconsented", true, true, false},
	}
	matrix := map[string][5]want{
		semconv.TermaSessionStartEvent:     {kept, kept, kept, kept, kept},
		semconv.TermaUserMessageEvent:      {{true, userText}, kept, {true, userText}, kept, {true, userText}},
		semconv.TermaAssistantMessageEvent: {{}, kept, {}, kept, {}},
		semconv.TermaModelCallEvent:        {kept, kept, kept, kept, kept},
		semconv.TermaToolCallEvent:         {{true, args}, {true, args}, kept, kept, {true, args}},
		semconv.TermaToolResultEvent:       {{}, {}, kept, kept, {}},
		semconv.TermaFilesTouchedEvent:     {kept, kept, kept, kept, kept},
		semconv.TermaSubagentCallEvent:     {kept, kept, kept, kept, kept},
		semconv.TermaSubagentEndEvent:      {kept, kept, kept, kept, kept},
		semconv.TermaCompactionEvent:       {kept, kept, kept, kept, kept},
		semconv.TermaNudgeEvent:            {{true, nudgeText}, {true, nudgeText}, {true, nudgeText}, kept, {true, nudgeText}},
		semconv.TermaSkillLoadedEvent:      {{true, skillName}, {true, skillName}, {true, skillName}, kept, {true, skillName}},
	}
	for event, wants := range matrix {
		for i, p := range policies {
			rule := ClassifyEventContent(event, p.prompts, p.tools, func() bool { return p.consented })
			w := wants[i]
			if rule.Keep != w.keep {
				t.Errorf("%s under %s: keep = %v, want %v", event, p.name, rule.Keep, w.keep)
				continue
			}
			for _, k := range w.strip {
				if !slices.Contains(rule.StripKeys, k) {
					t.Errorf("%s under %s keeps %s", event, p.name, k)
				}
			}
			for _, k := range slices.Concat(userText, args, nudgeText) {
				if rule.Keep && !slices.Contains(w.strip, k) && slices.Contains(rule.StripKeys, k) {
					t.Errorf("%s under %s strips %s", event, p.name, k)
				}
			}
		}
	}
}

func TestSkillLoadedContentPolicyBySource(t *testing.T) {
	cases := []struct {
		source               string
		prompts, toolContent bool
		wantStripped         bool
	}{
		{semconv.TermaSkillSourcePrompt, false, false, true},
		{semconv.TermaSkillSourcePrompt, true, false, false},
		{semconv.TermaSkillSourcePrompt, false, true, true},
		{semconv.TermaSkillSourcePrompt, true, true, false},
		{semconv.TermaSkillSourceTool, false, false, true},
		{semconv.TermaSkillSourceTool, true, false, true},
		{semconv.TermaSkillSourceTool, false, true, false},
		{semconv.TermaSkillSourceTool, true, true, false},
		{"", true, false, true},
		{"", false, true, true},
		{"", true, true, false},
	}
	for _, tc := range cases {
		if got := StripSkillName(tc.source, tc.prompts, tc.toolContent); got != tc.wantStripped {
			t.Errorf("StripSkillName(%q, prompts=%v, tools=%v) = %v, want %v", tc.source, tc.prompts, tc.toolContent, got, tc.wantStripped)
		}
	}
}
