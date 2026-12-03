package muse

import (
	"encoding/json"
	"os"
	"path/filepath"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookmgr"
)

const (
	settingsFile = "settings.json"
	hookTimeout  = 10
)

var museHooks = []struct {
	Event string
	Hook  string
	Async bool
}{
	{"SessionStart", eventSessionStart, true},
	{"PostToolUse", eventPostToolUse, true},
	{"PostToolBatch", eventPostToolBatch, true},
	{"Stop", eventStop, false},
	{"SessionEnd", eventSessionEnd, false},
	{"Interrupt", eventInterrupt, true},
}

func configDir(getenv func(string) string) (string, error) {
	if dir := getenv("XDG_CONFIG_HOME"); filepath.IsAbs(dir) {
		return filepath.Join(dir, museDataDirName), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", museDataDirName), nil
}

func eventHooks(command func(event string) string) ([]hookmgr.EventHook, error) {
	type handler struct {
		Type    string `json:"type"`
		Command string `json:"command"`
		Timeout int    `json:"timeout"`
		Async   bool   `json:"async"`
	}
	own := make([]hookmgr.EventHook, 0, len(museHooks))
	for _, h := range museHooks {
		entry, err := hookmgr.Group(h.Event, "", handler{Type: "command", Command: command(h.Hook), Timeout: hookTimeout, Async: h.Async})
		if err != nil {
			return nil, err
		}
		own = append(own, entry)
	}
	return own, nil
}

var settingsDefaults = map[string]json.RawMessage{"schema_version": json.RawMessage("1")}

func planHooks(dir string, command func(event string) string, install bool) (hookmgr.Plan, error) {
	own, err := eventHooks(command)
	if err != nil {
		return hookmgr.Plan{}, err
	}
	return hookmgr.MergeEventHooks(dir, hookmgr.HooksFile{Path: settingsFile, Defaults: settingsDefaults}, own, install)
}

func renderHooks(command func(event string) string) ([]byte, error) {
	own, err := eventHooks(command)
	if err != nil {
		return nil, err
	}
	return hookmgr.RenderEventHooks(hookmgr.HooksFile{Path: settingsFile, Defaults: settingsDefaults}, own)
}
