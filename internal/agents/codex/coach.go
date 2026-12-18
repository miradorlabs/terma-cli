package codex

import (
	"cmp"
	"context"
	"encoding/json"
	"path/filepath"

	"github.com/miradorlabs/terma-cli/internal/coach"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/notifications"
	"github.com/miradorlabs/terma-cli/internal/session"
)

var coachProfile = coach.Profile{Harness: name, RulesFile: "the project's AGENTS.md"}

func openCoach(env hookrun.Env, in *codexHookInput) (coach.Session, bool) {
	if session.ValidID(in.AgentID) || coach.Headless(env.Getenv, execRun) {
		return coach.Session{}, false
	}
	return coach.Open(env.StateDir, env.CoachAccount(), env.Getenv, name, in.SessionID, env.Time())
}

func coachStart(ctx context.Context, env hookrun.Env, in *codexHookInput) error {
	s, ok := openCoach(env, in)
	if !ok {
		return nil
	}
	return emitCoach(ctx, env, in, "SessionStart", s, s.Start(coachProfile))
}

func coachPrompt(env hookrun.Env, in *codexHookInput) (string, coach.Session) {
	s, ok := openCoach(env, in)
	if !ok {
		return "", s
	}
	text := s.Prompt(coachProfile, in.Prompt)
	return text, s
}

func coachCall(in *codexHookInput, cwd string) coach.Call {
	c := coach.CallFrom(in.ToolName, in.ToolInput, in.ToolResponse, in.ToolName == codexPatchTool)
	c.ID = in.ToolUseID
	if c.Edit {
		c.Command = ""
		c.Files, _ = codexEditedPaths(in, cwd)
		if len(c.Files) == 1 {
			path := c.Files[0]
			if !filepath.IsAbs(path) && cwd != "" {
				path = filepath.Join(cwd, path)
			}
			c.Shape, c.Result = path, coach.FileDigest(path)
		}
	}
	return c
}

func coachAfterTool(ctx context.Context, env hookrun.Env, in *codexHookInput) error {
	s, ok := openCoach(env, in)
	if !ok || in.ToolName == "" {
		return nil
	}
	return emitCoach(ctx, env, in, "PostToolUse", s, s.Tool(coachProfile, nil, []coach.Call{coachCall(in, cmp.Or(in.Cwd, env.Cwd))}, false))
}

func coachStop(env hookrun.Env, in *codexHookInput) error {
	s, ok := openCoach(env, in)
	if !ok {
		return nil
	}
	reason := s.Stop(in.LastMessage, in.StopHookActive, nil)
	if reason == "" || env.Stdout == nil {
		return nil
	}
	return json.NewEncoder(env.Stdout).Encode(blockOutput{Decision: "block", Reason: reason})
}

func interrupt(_ context.Context, env hookrun.Env) error {
	in, err := readCodexHookInput(env.Stdin)
	if err != nil {
		env.Logf("%v", err)
		return nil
	}
	if s, ok := openCoach(env, in); ok {
		s.Interrupted()
	}
	return nil
}

func recordCoachCommand(env hookrun.Env, in *codexHookInput) {
	if c, ok := notifications.ParseCommand(in.Prompt); ok && !session.ValidID(in.AgentID) {
		coach.RecordCommand(env.StateDir, name, in.SessionID, c.Verb, env.Time())
	}
}

type coachOutput struct {
	HookSpecificOutput promptContext `json:"hookSpecificOutput"`
	SystemMessage      string        `json:"systemMessage,omitempty"`
}

func emitCoach(ctx context.Context, env hookrun.Env, in *codexHookInput, event string, s coach.Session, text string) error {
	if text == "" || env.Stdout == nil {
		return nil
	}
	out := coachOutput{promptContext{HookEventName: event, AdditionalContext: text}, s.Notice()}
	if err := json.NewEncoder(env.Stdout).Encode(out); err != nil {
		return err
	}
	env.Cwd = cmp.Or(in.Cwd, env.Cwd)
	env.EmitNudges(ctx, codexTool, in.SessionID, event, in.TurnID, s.Nudges())
	return nil
}
