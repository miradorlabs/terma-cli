package grok

import (
	"context"
	"errors"
	"os"
	"path/filepath"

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
	{"PostToolUse", "search_replace|write|read_file|view_file|skill|read_skill|load_skill|spawn_subagent|get_command_or_subagent_output|kill_command_or_subagent", eventPostToolUse},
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

func planUserHooks(dir string, command func(event string) string, install bool) (hookmgr.Plan, error) {
	own, err := grokEventHooks(command)
	if err != nil {
		return hookmgr.Plan{}, err
	}
	return hookmgr.MergeEventHooks(dir, hookmgr.HooksFile{Path: hooksFileName}, own, install)
}

func grokEventHooks(command func(event string) string) ([]hookmgr.EventHook, error) {
	type hookCmd struct {
		Type    string `json:"type"`
		Command string `json:"command"`
		Timeout int    `json:"timeout,omitempty"`
	}
	own := make([]hookmgr.EventHook, 0, len(grokHooks))
	for _, h := range grokHooks {
		entry, err := hookmgr.Group(h.Event, h.Matcher, hookCmd{Type: "command", Command: command(h.Hook), Timeout: 10})
		if err != nil {
			return nil, err
		}
		own = append(own, entry)
	}
	return own, nil
}
