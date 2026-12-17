package cursor

import (
	"encoding/json"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/coach"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
)

var coachProfile = coach.Profile{Harness: cursorTool, RulesFile: "the project's AGENTS.md (or a .cursor/rules file)"}

var coachEditTools = map[string]bool{"Write": true, "StrReplace": true, "Edit": true, "MultiEdit": true, "Delete": true, "EditNotebook": true}

type coachOutput struct {
	AdditionalContext string `json:"additional_context"`
}

func openCoach(env hookrun.Env, in *cursorHookInput) (coach.Session, bool) {
	return coach.Open(env.StateDir, env.Getenv, cursorTool, in.id(), env.Time())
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

func coachTool(env hookrun.Env, in *cursorHookInput, failed bool) {
	s, ok := openCoach(env, in)
	if !ok || in.ToolName == "" {
		return
	}
	interrupted := strings.TrimSpace(string(in.IsInterrupt)) == "true"
	s.Observe(coach.Call{Tool: in.ToolName, Shape: coach.InputShape(in.ToolInput), Input: string(in.ToolInput), Failed: failed && !interrupted, Edit: coachEditTools[in.ToolName]})
	emitCoach(env, s.Take(coachProfile))
}

func coachHook(env hookrun.Env, in *cursorHookInput, hook string) {
	s, ok := openCoach(env, in)
	if !ok {
		return
	}
	switch hook {
	case "beforeSubmitPrompt":
		s.Turn(in.Prompt)
	case "preCompact":
		s.Compacted()
	}
}

func emitCoach(env hookrun.Env, text string) {
	if text == "" || env.Stdout == nil {
		return
	}
	_ = json.NewEncoder(env.Stdout).Encode(coachOutput{AdditionalContext: text})
}
