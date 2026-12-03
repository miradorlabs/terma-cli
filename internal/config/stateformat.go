package config

import (
	"os"
	"path/filepath"
	"strings"
)

const StateFormatFile = "format"

const stateFormat = "1"

func StateReady(stateDir string) bool {
	b, err := os.ReadFile(filepath.Join(stateDir, StateFormatFile))
	return err == nil && strings.TrimSpace(string(b)) == stateFormat
}

func MarkStateReady(stateDir string) error {
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		return err
	}
	return WriteFileAtomic(filepath.Join(stateDir, StateFormatFile), []byte(stateFormat+"\n"), 0o600)
}
