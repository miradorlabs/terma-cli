package copilot

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"

	"github.com/miradorlabs/terma-cli/internal/coach"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/notifications"
)

var coachProfile = coach.Profile{Harness: name, RulesFile: "the project's AGENTS.md or .github/copilot-instructions.md"}

const replyTail = 1 << 20

type stopOutput struct {
	Decision string `json:"decision"`
	Reason   string `json:"reason"`
}

func openCoach(env hookrun.Env, in *hookInput) (coach.Session, bool) {
	return coach.Open(env.StateDir, env.CoachAccount(), env.Getenv, name, in.SessionID, env.Time())
}

func coachStart(ctx context.Context, env hookrun.Env, in *hookInput) {
	if s, ok := openCoach(env, in); ok {
		_ = printCoach(ctx, env, "SessionStart", s, s.Start(coachProfile))
	}
}

func coachPrompt(env hookrun.Env, in *hookInput) (string, coach.Session) {
	if s, ok := openCoach(env, in); ok {
		return s.Prompt(coachProfile, in.Prompt), s
	}
	return "", coach.Session{}
}

func recordCoachCommand(env hookrun.Env, in *hookInput) {
	if c, ok := notifications.ParseCommand(in.Prompt); ok {
		coach.RecordCommand(env.StateDir, name, in.SessionID, c.Verb, env.Time())
	}
}

func coachTool(ctx context.Context, env hookrun.Env, in *hookInput, hook string) {
	s, ok := openCoach(env, in)
	if !ok || in.ToolName == "" {
		return
	}
	c := coach.CallFrom(in.ToolName, in.ToolInput, nil, editTools[in.ToolName])
	c.ID = cmp.Or(in.ToolUseID, in.ToolCallID)
	c.Failed = hook == "PostToolUseFailure" || in.ToolResult.ResultType != "" && in.ToolResult.ResultType != "success"
	if c.Failed && c.ID == "" {
		c.FailHook = hook
	}
	if c.Edit {
		c.Files = editedPaths(in.ToolInput)
	}
	s.Observe(c)
	_ = printCoach(ctx, env, hook, s, s.Take(coachProfile))
}

func printCoach(ctx context.Context, env hookrun.Env, hook string, s coach.Session, text string) error {
	if text == "" || env.Stdout == nil {
		return nil
	}
	if err := printContext(env, text); err != nil {
		return err
	}
	env.EmitNudges(ctx, name, s.ID, hook, "", s.Nudges())
	return nil
}

func coachStop(env hookrun.Env, in *hookInput) {
	s, ok := openCoach(env, in)
	if !ok {
		return
	}
	reason := s.Stop(lastReply(in.transcript()), in.StopHookActive, nil)
	if reason != "" && env.Stdout != nil {
		_ = json.NewEncoder(env.Stdout).Encode(stopOutput{Decision: "block", Reason: reason})
	}
}

func lastReply(path string) string {
	if path == "" || !filepath.IsAbs(path) || filepath.Base(path) != copilotEventsName {
		return ""
	}
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return ""
	}
	if _, err := f.Seek(max(0, info.Size()-replyTail), io.SeekStart); err != nil {
		return ""
	}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64<<10), replyTail)
	reply := ""
	for sc.Scan() {
		line := sc.Bytes()
		if !bytes.Contains(line, []byte(`"assistant.message"`)) && !bytes.Contains(line, []byte(`"user.message"`)) {
			continue
		}
		var ev struct {
			Type    string `json:"type"`
			AgentID string `json:"agentId"`
			Data    struct {
				Content          string `json:"content"`
				AgentID          string `json:"agentId"`
				ParentToolCallID string `json:"parentToolCallId"`
			} `json:"data"`
		}
		if json.Unmarshal(line, &ev) != nil || ev.AgentID != "" || ev.Data.AgentID != "" || ev.Data.ParentToolCallID != "" {
			continue
		}
		switch ev.Type {
		case "user.message":
			reply = ""
		case "assistant.message":
			reply = ev.Data.Content
		}
	}
	return reply
}
