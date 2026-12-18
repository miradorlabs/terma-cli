package gemini

import (
	"encoding/json"

	"github.com/miradorlabs/terma-cli/internal/coach"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/notifications"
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
	return coach.Open(env.StateDir, env.CoachAccount(), env.Getenv, geminiTool, in.SessionID, env.Time())
}

func coachStart(env hookrun.Env, in *geminiHookInput) {
	if s, ok := openCoach(env, in); ok {
		emitCoach(env, "SessionStart", s.Start(coachProfile))
	}
}

type decisionOutput struct {
	Decision string `json:"decision"`
	Reason   string `json:"reason"`
}

func emitDecision(env hookrun.Env, decision, reason string) {
	if reason == "" || env.Stdout == nil {
		return
	}
	_ = json.NewEncoder(env.Stdout).Encode(decisionOutput{Decision: decision, Reason: reason})
}

func coachPrompt(env hookrun.Env, in *geminiHookInput) {
	if msg, ok := env.NotificationCommand(in.Prompt); ok {
		if c, ok := notifications.ParseCommand(in.Prompt); ok {
			coach.RecordCommand(env.StateDir, geminiTool, in.SessionID, c.Verb, env.Time())
		}
		emitDecision(env, "deny", msg)
		return
	}
	if s, ok := openCoach(env, in); ok {
		emitCoach(env, "BeforeAgent", s.Prompt(coachProfile, in.Prompt))
	}
}

func coachAfterAgent(env hookrun.Env, in *geminiHookInput) {
	if s, ok := openCoach(env, in); ok {
		emitDecision(env, "block", s.Stop(in.PromptResponse, in.StopHookActive, nil))
	}
}

func coachAfterTool(env hookrun.Env, in *geminiHookInput) {
	s, ok := openCoach(env, in)
	if !ok || in.ToolName == "" {
		return
	}
	c := coach.CallFrom(in.ToolName, in.ToolInput, in.ToolResponse, geminiEditTools[in.ToolName])
	if c.Edit {
		c.Result = coach.FileDigest(c.Shape)
	}
	emitCoach(env, "AfterTool", s.Tool(coachProfile, nil, []coach.Call{c}, false))
}

func emitCoach(env hookrun.Env, event, text string) {
	if text == "" || env.Stdout == nil {
		return
	}
	_ = json.NewEncoder(env.Stdout).Encode(coachOutput{coachContext{HookEventName: event, AdditionalContext: text}})
}
