package muse

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"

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

var onWindows = runtime.GOOS == "windows"

const unwritableNote = "Muse Code runs hooks through cmd.exe and escapes every quote, so terma's path must hold no spaces or characters cmd treats specially, and terma's folders none of & | < > ^ % ! ( ) \". Left Muse Code's hooks unwritten; move terma to such a folder and run `terma setup` again"

var errUnwritable = errors.New("no quote-free cmd.exe line for terma's path")

func hookLine(command string, windows bool) (string, error) {
	if !windows {
		return command, nil
	}
	line, ok := hookmgr.CmdBareWrap(command)
	if !ok {
		return "", errUnwritable
	}
	return line, nil
}

func eventHooks(command func(event string) string, windows bool) ([]hookmgr.EventHook, error) {
	type handler struct {
		Type    string `json:"type"`
		Command string `json:"command"`
		Timeout int    `json:"timeout"`
		Async   bool   `json:"async"`
	}
	own := make([]hookmgr.EventHook, 0, len(museHooks))
	for _, h := range museHooks {
		line, err := hookLine(command(h.Hook), windows)
		if err != nil {
			return nil, err
		}
		entry, err := hookmgr.Group(h.Event, "", handler{Type: "command", Command: line, Timeout: hookTimeout, Async: h.Async})
		if err != nil {
			return nil, err
		}
		own = append(own, entry)
	}
	return own, nil
}

var settingsDefaults = map[string]json.RawMessage{"schema_version": json.RawMessage("1")}

func planHooks(dir string, command func(event string) string, install bool) (hookmgr.Plan, error) {
	own, err := eventHooks(command, install && onWindows)
	if errors.Is(err, errUnwritable) {
		plan, removeErr := planHooks(dir, command, false)
		plan.Notes = append(plan.Notes, unwritableNote)
		return plan, removeErr
	}
	if err != nil {
		return hookmgr.Plan{}, err
	}
	return hookmgr.MergeEventHooks(dir, hookmgr.HooksFile{Path: settingsFile, Defaults: settingsDefaults}, own, install)
}

func renderHooks(command func(event string) string) ([]byte, error) {
	own, err := eventHooks(command, false)
	if err != nil {
		return nil, err
	}
	return hookmgr.RenderEventHooks(hookmgr.HooksFile{Path: settingsFile, Defaults: settingsDefaults}, own)
}
