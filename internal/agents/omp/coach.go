package omp

import (
	"cmp"
	"context"
	"encoding/json"

	"github.com/miradorlabs/terma-cli/internal/coach"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/session"
)

var coachProfile = coach.Profile{Harness: name, RulesFile: "the project's AGENTS.md"}

const (
	eventNotify         = "omp-notify"
	eventCoachTool      = "omp-tool"
	eventCoachStop      = "omp-stop"
	eventCoachInterrupt = "omp-interrupt"
)

type coachInput struct {
	Cwd        string          `json:"cwd"`
	SessionID  string          `json:"session_id"`
	Tool       string          `json:"tool"`
	ToolCallID string          `json:"tool_call_id"`
	Input      json.RawMessage `json:"input"`
	Files      []string        `json:"files"`
	Failed     bool            `json:"failed"`
	Error      string          `json:"error"`
	Reply      string          `json:"reply"`
}

func openCoach(env hookrun.Env) (*coachInput, coach.Session, bool) {
	in, err := hookrun.ReadInput[coachInput](env.Stdin)
	if err != nil || !session.ValidID(in.SessionID) {
		return nil, coach.Session{}, false
	}
	s, ok := coach.Open(env.StateDir, env.CoachAccount(), env.Getenv, name, in.SessionID, env.Time())
	return in, s, ok
}

func coachTool(ctx context.Context, env hookrun.Env) error {
	in, s, ok := openCoach(env)
	if !ok || in.Tool == "" {
		return nil
	}
	c := coach.CallFrom(in.Tool, in.Input, nil, len(in.Files) > 0)
	c.ID, c.Failed, c.Error, c.Files = in.ToolCallID, in.Failed, in.Error, in.Files
	if len(in.Files) == 1 {
		c.EditedFile(in.Files[0], cmp.Or(in.Cwd, env.Cwd))
	}
	s.Observe(c)
	env.Cwd = cmp.Or(in.Cwd, env.Cwd)
	return env.WriteCoach(ctx, eventCoachTool, "", s, s.Take(coachProfile))
}

func coachStop(_ context.Context, env hookrun.Env) error {
	if in, s, ok := openCoach(env); ok {
		s.Stop(in.Reply, false)
	}
	return nil
}

func coachInterrupt(_ context.Context, env hookrun.Env) error {
	if _, s, ok := openCoach(env); ok {
		s.Interrupted()
	}
	return nil
}
