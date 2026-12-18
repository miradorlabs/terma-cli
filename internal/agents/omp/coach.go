package omp

import (
	"cmp"
	"context"
	"encoding/json"
	"io"

	"github.com/miradorlabs/terma-cli/internal/coach"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/notifications"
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
	Active     bool            `json:"active"`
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
		c.Result = coach.FileDigest(in.Files[0])
	}
	s.Observe(c)
	env.Cwd = cmp.Or(in.Cwd, env.Cwd)
	return env.WriteCoach(ctx, eventCoachTool, "", s, s.Take(coachProfile))
}

func coachStop(_ context.Context, env hookrun.Env) error {
	if in, s, ok := openCoach(env); ok {
		return writeCoach(env, s.Stop(in.Reply, in.Active, nil))
	}
	return nil
}

func coachInterrupt(_ context.Context, env hookrun.Env) error {
	if _, s, ok := openCoach(env); ok {
		s.Interrupted()
	}
	return nil
}

func recordCoachCommand(env hookrun.Env, sessionID, text string) {
	if c, ok := notifications.ParseCommand(text); ok && session.ValidID(sessionID) {
		coach.RecordCommand(env.StateDir, name, sessionID, c.Verb, env.Time())
	}
}

func writeCoach(env hookrun.Env, text string) error {
	if text == "" || env.Stdout == nil {
		return nil
	}
	_, err := io.WriteString(env.Stdout, text)
	return err
}
