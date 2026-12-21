package opencode

import (
	"cmp"
	"context"
	"encoding/json"
	"path/filepath"

	"github.com/miradorlabs/terma-cli/internal/coach"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
)

var coachProfile = coach.Profile{Harness: name, RulesFile: "the project's AGENTS.md"}

const (
	eventCoachTool      = "opencode-tool"
	eventCoachStop      = "opencode-stop"
	eventCoachInterrupt = "opencode-interrupt"
	eventCoachCompact   = "opencode-compact"
)

var coachEditTools = map[string]bool{"write": true, "edit": true, "patch": true, "apply_patch": true, "multiedit": true}

type coachInput struct {
	SessionID   string          `json:"session_id"`
	Cwd         string          `json:"cwd"`
	Parent      string          `json:"parent_session_id"`
	Prompt      string          `json:"prompt"`
	PromptHash  string          `json:"prompt_hash"`
	TurnID      string          `json:"turn_id"`
	ObserveOnly bool            `json:"observe_only"`
	Tool        string          `json:"tool"`
	CallID      string          `json:"call_id"`
	Args        json.RawMessage `json:"args"`
	Files       []string        `json:"files"`
	Failed      bool            `json:"failed"`
	Error       string          `json:"error"`
	Reply       string          `json:"reply"`
}

func openCoach(env hookrun.Env, in *coachInput) (coach.Session, bool) {
	if in.Parent != "" {
		return coach.Session{}, false
	}
	s, ok := coach.Open(env.StateDir, env.CoachAccount(), env.Getenv, name, in.SessionID, env.Time())
	if !ok || coach.Headless(env.Getenv, runCommand) {
		return coach.Session{}, false
	}
	return s, true
}

func readCoachInput(env hookrun.Env) (*coachInput, bool) {
	in, err := hookrun.ReadInput[coachInput](env.Stdin)
	if err != nil || in.SessionID == "" {
		return nil, false
	}
	return in, true
}

func coachTool(ctx context.Context, env hookrun.Env) error {
	in, ok := readCoachInput(env)
	if !ok || in.Tool == "" {
		return nil
	}
	s, ok := openCoach(env, in)
	if !ok {
		return nil
	}
	c := coach.CallFrom(in.Tool, in.Args, nil, coachEditTools[in.Tool])
	c.ID, c.Failed, c.Error = in.CallID, in.Failed, in.Error
	if c.Edit {
		files := in.Files
		if len(files) == 0 && c.Shape != "" {
			files = []string{c.Shape}
		}
		for _, f := range files {
			if !filepath.IsAbs(f) && in.Cwd != "" {
				f = filepath.Join(in.Cwd, f)
			}
			c.Files = append(c.Files, f)
		}
		if len(c.Files) == 1 {
			c.Shape, c.Result = c.Files[0], coach.FileDigest(c.Files[0])
		}
	}
	s.Observe(c)
	if in.ObserveOnly || env.Stdout == nil {
		return nil
	}
	env.Cwd = cmp.Or(in.Cwd, env.Cwd)
	return env.WriteCoach(ctx, eventCoachTool, in.TurnID, s, s.Take(coachProfile))
}

func coachStop(_ context.Context, env hookrun.Env) error {
	in, ok := readCoachInput(env)
	if !ok {
		return nil
	}
	if s, ok := openCoach(env, in); ok {
		s.Stop(in.Reply, false)
	}
	return nil
}

func coachCompact(_ context.Context, env hookrun.Env) error {
	if in, ok := readCoachInput(env); ok {
		if s, ok := openCoach(env, in); ok {
			s.Compacted()
		}
	}
	return nil
}

func coachInterrupt(_ context.Context, env hookrun.Env) error {
	if in, ok := readCoachInput(env); ok {
		if s, ok := openCoach(env, in); ok {
			s.Interrupted()
		}
	}
	return nil
}
