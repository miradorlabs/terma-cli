package antigravity

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"os"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/coach"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/notifications"
)

var coachProfile = coach.Profile{Harness: antigravityTool, RulesFile: "the project's AGENTS.md or GEMINI.md"}

const (
	antigravityCanceled  = "USER_CANCELED"
	antigravityReplyScan = 1 << 20
)

type antigravityContinue struct {
	Decision string `json:"decision"`
	Reason   string `json:"reason"`
}

func openCoach(env hookrun.Env, in *antigravityHookInput) (coach.Session, bool) {
	return coach.Open(env.StateDir, env.CoachAccount(), env.Getenv, antigravityTool, in.id(), env.Time())
}

func coachInvocation(env hookrun.Env, in *antigravityHookInput, userTurn bool) (string, coach.Session) {
	s, ok := openCoach(env, in)
	if !ok {
		return "", s
	}
	if userTurn {
		return s.Prompt(coachProfile, in.LastUserInput), s
	}
	return s.Take(coachProfile), s
}

func coachObserve(env hookrun.Env, in *antigravityHookInput) {
	s, ok := openCoach(env, in)
	if !ok || in.ToolCall == nil || in.ToolCall.Name == "" {
		return
	}
	name, args := in.ToolCall.Name, in.ToolCall.Args
	lower := strings.ToLower(name)
	files := antigravityCallEditedPaths(name, args)
	c := coach.Call{
		Tool:    name,
		Shape:   coach.InputShapeWith(args, []string{"CommandLine", "command"}, []string{"TargetFile", "AbsolutePath", "path"}),
		Input:   coach.CanonicalInput(args),
		Failed:  strings.TrimSpace(in.Error) != "",
		Edit:    len(files) > 0 || strings.Contains(lower, "edit") || strings.Contains(lower, "write"),
		Command: antigravityCommandLine(args),
		Files:   files,
	}
	if c.Edit && len(files) == 1 {
		c.Result = coach.FileDigest(files[0])
	}
	s.Observe(c)
}

func antigravityCommandLine(args json.RawMessage) string {
	var in struct {
		CommandLine string `json:"CommandLine"`
		Command     string `json:"command"`
	}
	_ = json.Unmarshal(args, &in)
	if in.CommandLine != "" {
		return in.CommandLine
	}
	return in.Command
}

func coachStop(env hookrun.Env, in *antigravityHookInput) string {
	s, ok := openCoach(env, in)
	if !ok {
		return ""
	}
	if in.TerminationReason == antigravityCanceled {
		s.Interrupted()
		return ""
	}
	active := in.ContinuationActive != nil && *in.ContinuationActive
	return s.Stop(lastAntigravityReply(antigravityTranscript(in)), active, nil)
}

func antigravityStopOutput(env hookrun.Env, reason string) {
	if reason == "" || env.Stdout == nil {
		antigravityAck(env)
		return
	}
	_ = json.NewEncoder(env.Stdout).Encode(antigravityContinue{Decision: "continue", Reason: reason})
}

func lastAntigravityReply(path string) string {
	if path == "" {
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
	start := max(info.Size()-antigravityReplyScan, 0)
	if _, err := f.Seek(start, io.SeekStart); err != nil {
		return ""
	}
	br := bufio.NewReaderSize(f, 64<<10)
	if start > 0 {
		if _, err := br.ReadBytes('\n'); err != nil {
			return ""
		}
	}
	reply := ""
	for {
		line, err := br.ReadBytes('\n')
		if len(bytes.TrimSpace(line)) > 0 {
			var s antigravityStep
			if json.Unmarshal(line, &s) == nil {
				switch {
				case s.Type == "USER_INPUT":
					reply = ""
				case s.Type == "PLANNER_RESPONSE" && strings.TrimSpace(s.Content) != "":
					reply = s.Content
				}
			}
		}
		if err != nil {
			return reply
		}
	}
}

func recordAntigravityCommand(env hookrun.Env, in *antigravityHookInput) {
	if c, ok := notifications.ParseCommand(in.LastUserInput); ok {
		coach.RecordCommand(env.StateDir, antigravityTool, in.id(), c.Verb, env.Time())
	}
}
