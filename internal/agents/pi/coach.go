package pi

import (
	"cmp"
	"context"
	"encoding/json"
	"io"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/coach"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
)

var coachProfile = coach.Profile{Harness: name, RulesFile: "the project's AGENTS.md"}

var coachEditTools = map[string]bool{"write": true, "edit": true}

type coachInput struct {
	SessionID string          `json:"session_id"`
	Cwd       string          `json:"cwd"`
	TurnID    string          `json:"turn_id"`
	Prompt    string          `json:"prompt"`
	Text      string          `json:"text"`
	Tool      string          `json:"tool"`
	ToolID    string          `json:"tool_call_id"`
	Input     json.RawMessage `json:"input"`
	IsError   bool            `json:"is_error"`
	Error     string          `json:"error"`
	Files     []string        `json:"files"`
	Reply     string          `json:"reply"`
}

const (
	eventCoachPrompt = name + "-coach-prompt"
	eventCoachTool   = name + "-coach-tool"
)

func coachEvents() map[string]agents.Handler {
	return map[string]agents.Handler{
		eventCoachPrompt:        coachPrompt,
		eventCoachTool:          coachTool,
		name + "-coach-stop":    coachStop,
		name + "-coach-compact": coachCompact,
		name + "-command":       coachCommand,
	}
}

func readCoach(env hookrun.Env) (*coachInput, coach.Session, bool) {
	in, err := hookrun.ReadInput[coachInput](env.Stdin)
	if err != nil {
		env.Logf("%v", err)
		return nil, coach.Session{}, false
	}
	s, ok := coach.Open(env.StateDir, env.CoachAccount(), env.Getenv, name, in.SessionID, env.Time())
	return in, s, ok
}

func say(env hookrun.Env, text string) error {
	if text == "" || env.Stdout == nil {
		return nil
	}
	_, err := io.WriteString(env.Stdout, text)
	return err
}

func coachPrompt(ctx context.Context, env hookrun.Env) error {
	in, s, ok := readCoach(env)
	if !ok {
		return nil
	}
	env.Cwd = cmp.Or(in.Cwd, env.Cwd)
	return env.WriteCoach(ctx, eventCoachPrompt, in.TurnID, s, s.Prompt(coachProfile, in.Prompt))
}

func coachTool(ctx context.Context, env hookrun.Env) error {
	in, s, ok := readCoach(env)
	if !ok || in.Tool == "" {
		return nil
	}
	c := coach.CallFrom(in.Tool, in.Input, nil, coachEditTools[strings.ToLower(in.Tool)])
	c.ID, c.Failed, c.Files = in.ToolID, in.IsError, in.Files
	if c.Failed {
		c.Error = in.Error
	}
	if c.Edit && len(in.Files) == 1 {
		c.Shape, c.Result = in.Files[0], coach.FileDigest(in.Files[0])
	}
	env.Cwd = cmp.Or(in.Cwd, env.Cwd)
	return env.WriteCoach(ctx, eventCoachTool, in.TurnID, s, s.Tool(coachProfile, nil, []coach.Call{c}, false))
}

func coachStop(_ context.Context, env hookrun.Env) error {
	in, s, ok := readCoach(env)
	if !ok {
		return nil
	}
	s.Stop(in.Reply, false)
	return nil
}

func coachCompact(_ context.Context, env hookrun.Env) error {
	if _, s, ok := readCoach(env); ok {
		s.Compacted()
	}
	return nil
}

func coachCommand(_ context.Context, env hookrun.Env) error {
	in, err := hookrun.ReadInput[coachInput](env.Stdin)
	if err != nil {
		env.Logf("%v", err)
		return nil
	}
	msg, ok := env.NotificationCommand(in.Text)
	if !ok {
		return nil
	}
	return say(env, msg)
}
