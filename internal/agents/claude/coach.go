package claude

import (
	"encoding/json"

	"github.com/miradorlabs/terma-cli/internal/coach"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
)

var coachProfile = coach.Profile{Harness: name, RulesFile: "the project's CLAUDE.md or AGENTS.md"}

func openCoach(env hookrun.Env, in *claudeHookInput) (coach.Session, bool) {
	return coach.Open(env.StateDir, env.Getenv, name, in.SessionID, env.Time())
}

func coachObserve(s coach.Session, in *claudeHookInput) {
	if in.TranscriptPath == "" {
		return
	}
	s.ObserveScan(func(offset int64) (int64, []coach.Call) { return scanCoachTranscript(in.TranscriptPath, offset) })
}

func coachStart(env hookrun.Env, in *claudeHookInput) error {
	s, ok := openCoach(env, in)
	if !ok || env.Stdout == nil {
		return nil
	}
	return emitCoach(env, "SessionStart", s.Start(coachProfile))
}

func coachPrompt(env hookrun.Env, in *claudeHookInput) string {
	s, ok := openCoach(env, in)
	if !ok {
		return ""
	}
	coachObserve(s, in)
	return s.Prompt(coachProfile, in.Prompt)
}

func coachAfterTool(env hookrun.Env, in *claudeHookInput) error {
	s, ok := openCoach(env, in)
	if !ok || env.Stdout == nil {
		return nil
	}
	coachObserve(s, in)
	return emitCoach(env, "PostToolUse", s.Take(coachProfile))
}

func emitCoach(env hookrun.Env, event, text string) error {
	if text == "" || env.Stdout == nil {
		return nil
	}
	return json.NewEncoder(env.Stdout).Encode(promptOutput{promptContext{HookEventName: event, AdditionalContext: text}})
}
