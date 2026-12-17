package gemini

import (
	"encoding/json"

	"github.com/miradorlabs/terma-cli/internal/coach"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
)

var coachProfile = coach.Profile{Harness: geminiTool, RulesFile: "the project's GEMINI.md or AGENTS.md"}

type coachContext struct {
	HookEventName     string `json:"hookEventName"`
	AdditionalContext string `json:"additionalContext"`
}

type coachOutput struct {
	HookSpecificOutput coachContext `json:"hookSpecificOutput"`
}

func openCoach(env hookrun.Env, in *geminiHookInput) (coach.Session, bool) {
	return coach.Open(env.StateDir, env.Getenv, geminiTool, in.SessionID, env.Time())
}

func coachStart(env hookrun.Env, in *geminiHookInput) {
	if s, ok := openCoach(env, in); ok {
		emitCoach(env, "SessionStart", s.Start(coachProfile))
	}
}

func coachPrompt(env hookrun.Env, in *geminiHookInput) {
	if s, ok := openCoach(env, in); ok {
		emitCoach(env, "BeforeAgent", s.Prompt(coachProfile, in.Prompt))
	}
}

func coachAfterTool(env hookrun.Env, in *geminiHookInput) {
	s, ok := openCoach(env, in)
	if !ok || in.ToolName == "" {
		return
	}
	s.Observe(coach.CallFrom(in.ToolName, in.ToolInput, in.ToolResponse, geminiEditTools[in.ToolName]))
	emitCoach(env, "AfterTool", s.Take(coachProfile))
}

func emitCoach(env hookrun.Env, event, text string) {
	if text == "" || env.Stdout == nil {
		return
	}
	_ = json.NewEncoder(env.Stdout).Encode(coachOutput{coachContext{HookEventName: event, AdditionalContext: text}})
}
