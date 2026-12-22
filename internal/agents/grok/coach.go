package grok

import (
	"cmp"

	"github.com/miradorlabs/terma-cli/internal/coach"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
)

var coachProfile = coach.Profile{Harness: name, RulesFile: "the project's AGENTS.md"}

var coachEditTools = map[string]bool{"search_replace": true, "write": true}

func openCoach(env hookrun.Env, in *grokHookInput) (coach.Session, bool) {
	if in.child() {
		return coach.Session{}, false
	}
	return env.OpenCoach(name, in.SessionID, in.Cwd)
}

func coachTurn(env hookrun.Env, in *grokHookInput) {
	if s, ok := openCoach(env, in); ok && in.SubagentID == "" {
		s.Turn(in.Prompt)
	}
}

func coachAfterTool(env hookrun.Env, in *grokHookInput) (string, coach.Session) {
	s, ok := openCoach(env, in)
	if !ok {
		return "", s
	}
	if in.ToolName != "" {
		edited := coachEditTools[in.ToolName] && (in.ToolName != "search_replace" || editsApplied(in.ToolResponse))
		c := coach.CallFrom(in.ToolName, in.ToolInput, in.ToolResponse, edited)
		c.ID = in.ToolUseID
		if c.Edit && !c.Failed && c.Shape != "" {
			c.EditedFile(c.Shape, cmp.Or(in.Cwd, env.Cwd))
		}
		s.Observe(c)
	}
	return s.Take(coachProfile), s
}

func coachStop(env hookrun.Env, in *grokHookInput) error {
	s, ok := openCoach(env, in)
	if !ok || in.SubagentID != "" {
		return nil
	}
	s.Stop(in.LastAssistantMessage, in.StopHookActive)
	return nil
}
