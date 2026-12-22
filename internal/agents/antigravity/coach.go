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
)

var coachProfile = coach.Profile{Harness: antigravityTool, RulesFile: "the project's AGENTS.md or GEMINI.md"}

const (
	antigravityCanceled  = "USER_CANCELED"
	antigravityReplyScan = 1 << 20
)

func openCoach(env hookrun.Env, in *antigravityHookInput) (coach.Session, bool) {
	return env.OpenCoach(antigravityTool, in.id(), in.cwd(env.Cwd))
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

func coachTurn(env hookrun.Env, in *antigravityHookInput, content string) {
	if s, ok := openCoach(env, in); ok {
		if prompt, found := antigravityPrompt(content); found {
			content = prompt
		}
		s.Turn(content)
	}
}

func coachCompacted(env hookrun.Env, in *antigravityHookInput) {
	if s, ok := openCoach(env, in); ok {
		s.Compacted()
	}
}

func coachObserve(env hookrun.Env, in *antigravityHookInput) {
	s, ok := openCoach(env, in)
	if !ok || in.ToolCall == nil || in.ToolCall.Name == "" {
		return
	}
	s.Observe(observedCall(in, in.cwd(env.Cwd)))
}

func observedCall(in *antigravityHookInput, cwd string) coach.Call {
	name, args := in.ToolCall.Name, in.ToolCall.Args
	lower := strings.ToLower(name)
	files := antigravityCallEditedPaths(name, args)
	c := coach.Call{
		Tool:    name,
		Shape:   coach.InputShapeWith(args, []string{"CommandLine", "command"}, []string{"TargetFile", "AbsolutePath", "path"}),
		Input:   coach.CanonicalInput(args),
		Failed:  strings.TrimSpace(in.Error) != "",
		Error:   in.Error,
		Edit:    len(files) > 0 || strings.Contains(lower, "edit") || strings.Contains(lower, "write"),
		Command: antigravityCommandLine(args),
		Files:   files,
	}
	if c.Edit && len(files) == 1 {
		c.EditedFile(files[0], cwd)
	}
	return c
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

func coachStop(env hookrun.Env, in *antigravityHookInput) {
	s, ok := openCoach(env, in)
	if !ok {
		return
	}
	if in.TerminationReason == antigravityCanceled {
		s.Interrupted()
		return
	}
	active := in.ContinuationActive != nil && *in.ContinuationActive
	s.Stop(lastAntigravityReply(antigravityTranscript(in)), active)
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
