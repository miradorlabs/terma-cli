package grok

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookmgr"
)

const (
	homeEnv       = "GROK_HOME"
	hooksFileName = "terma.json"
)

var grokHooks = []struct {
	Event   string
	Matcher string
	Hook    string
}{
	{"SessionStart", "", eventSessionStart},
	{"UserPromptSubmit", "", eventUserPromptSubmit},
	{"PostToolUse", "search_replace|write|run_terminal_command|spawn_subagent|get_command_or_subagent_output|kill_command_or_subagent", eventPostToolUse},
	{"SubagentStart", "", eventSubagentStart},
	{"Stop", "", eventStop},
	{"SessionEnd", "", eventSessionEnd},
}

func grokHome() (string, error) {
	if dir := os.Getenv(homeEnv); dir != "" {
		return filepath.Abs(dir)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".grok"), nil
}

func (Agent) UserHooksPath() (string, error) {
	home, err := grokHome()
	return filepath.Join(home, "hooks", hooksFileName), err
}

func (Agent) PlanUserHooks(dir string, command func(string) string, install bool) (hookmgr.Plan, error) {
	if why, old := tooOld(context.Background()); install && old {
		return hookmgr.Plan{}, errors.New(why)
	}
	return planUserHooks(dir, command, install)
}

func (Agent) PlanUserHooksStatic(dir string, command func(string) string, install bool) (hookmgr.Plan, error) {
	return planUserHooks(dir, command, install)
}

var onWindows = runtime.GOOS == "windows"

func planUserHooks(dir string, command func(event string) string, install bool) (hookmgr.Plan, error) {
	own, err := grokEventHooks(command, install && onWindows)
	if err != nil {
		return hookmgr.Plan{}, err
	}
	return hookmgr.MergeEventHooks(dir, hookmgr.HooksFile{Path: hooksFileName}, own, install)
}

func grokEventHooks(command func(event string) string, windows bool) ([]hookmgr.EventHook, error) {
	type hookCmd struct {
		Type    string `json:"type"`
		Command string `json:"command"`
		Timeout int    `json:"timeout,omitempty"`
	}
	own := make([]hookmgr.EventHook, 0, len(grokHooks))
	for _, h := range grokHooks {
		line := command(h.Hook)
		if windows {
			var ok bool
			if line, ok = hookmgr.WindowsHookCommand(hookmgr.SystemCmd(), line); !ok {
				return nil, fmt.Errorf("no Windows hook command for %q: grok runs hooks through PowerShell, and terma's path, or %s, holds a character PowerShell or cmd would not pass on as written", command(h.Hook), hookmgr.SystemCmd())
			}
		}
		entry, err := hookmgr.Group(h.Event, h.Matcher, hookCmd{Type: "command", Command: line, Timeout: 10})
		if err != nil {
			return nil, err
		}
		own = append(own, entry)
	}
	return own, nil
}
