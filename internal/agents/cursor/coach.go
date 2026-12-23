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

func openCoach(env hookrun.Env, in *cursorHookInput) (coach.Session, bool) {
	return env.OpenCoach(cursorTool, in.id())
}

func coachStart(env hookrun.Env, in *cursorHookInput) {
	s, ok := openCoach(env, in)
	if !ok {
		return
	}
	text := s.Start(coachProfile)
	s.Compacted()
	emitCoach(env, text)
}

func coachTake(env hookrun.Env, in *cursorHookInput) {
	if s, ok := openCoach(env, in); ok {
		emitCoach(env, s.Take(coachProfile))
	}
}

func coachCompacted(env hookrun.Env, in *cursorHookInput) {
	if s, ok := openCoach(env, in); ok {
		s.Compacted()
	}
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

func emitCoach(env hookrun.Env, text string) {
	if text == "" || env.Stdout == nil {
		return
	}
	_ = json.NewEncoder(env.Stdout).Encode(coachOutput{AdditionalContext: text})
}
