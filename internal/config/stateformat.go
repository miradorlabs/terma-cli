package config

import (
	"os"
	"path/filepath"
)

const StateFormatFile = "state-format"

const stateFormat = "solo-1\n"

func StateCurrent(stateDir string) bool {
	b, err := os.ReadFile(filepath.Join(stateDir, StateFormatFile))
	return err == nil && string(b) == stateFormat
}

func MarkStateCurrent(stateDir string) error {
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		return err
	}
	return WriteFileAtomic(filepath.Join(stateDir, StateFormatFile), []byte(stateFormat), 0o600)
}
