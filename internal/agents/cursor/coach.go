package cursor

import (
	"encoding/json"

	"github.com/miradorlabs/terma-cli/internal/coach"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
)

var coachProfile = coach.Profile{Harness: cursorTool, RulesFile: "the project's AGENTS.md (or a .cursor/rules file)"}

type coachOutput struct {
	AdditionalContext string `json:"additional_context"`
}

type promptBlock struct {
	Continue    bool   `json:"continue"`
	UserMessage string `json:"user_message"`
}

func openCoach(env hookrun.Env, in *cursorHookInput) coach.Session {
	s, ok := env.OpenCoach(cursorTool, in.id())
	if !ok || in.ParentConversationID != "" || in.SubagentID != "" {
		return coach.Session{}
	}
	return s
}

func coachStart(env hookrun.Env, in *cursorHookInput) {
	s := openCoach(env, in)
	if err := s.Start(coachProfile, func(guide string) error { return emitCoach(env, guide) }); err != nil {
		env.Logf("coach: %v", err)
	}
	s.Compacted()
}

func coachTake(env hookrun.Env, in *cursorHookInput) {
	if err := openCoach(env, in).Take(coachProfile, func(guide string) error { return emitCoach(env, guide) }); err != nil {
		env.Logf("coach: %v", err)
	}
}

func coachCompacted(env hookrun.Env, in *cursorHookInput) {
	openCoach(env, in).Compacted()
}

func coachCommand(env hookrun.Env, in *cursorHookInput) bool {
	msg, ok := env.NotificationCommand(in.Prompt)
	if !ok {
		return false
	}
	if env.Stdout != nil {
		_ = json.NewEncoder(env.Stdout).Encode(promptBlock{Continue: false, UserMessage: msg})
	}
	return true
}

func emitCoach(env hookrun.Env, text string) error {
	if text == "" || env.Stdout == nil {
		return nil
	}
	return json.NewEncoder(env.Stdout).Encode(coachOutput{AdditionalContext: text})
}
