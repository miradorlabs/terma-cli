package config

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

const RecordsDirFile = "setup-dir"

func RecordsDir(dir, stateDir string) (string, error) {
	if stateDir == "" {
		return dir, nil
	}
	data, err := os.ReadFile(filepath.Join(stateDir, RecordsDirFile))
	if errors.Is(err, fs.ErrNotExist) {
		return dir, nil
	}
	if err != nil {
		return dir, err
	}
	recorded := strings.TrimSpace(string(data))
	if !filepath.IsAbs(recorded) {
		return dir, errors.New(filepath.Join(stateDir, RecordsDirFile) + " does not name a folder")
	}
	switch _, err := os.Stat(filepath.Join(recorded, SetupDir)); {
	case err == nil:
		return recorded, nil
	case errors.Is(err, fs.ErrNotExist):
		return dir, nil
	default:
		return dir, err
	}
}

func SaveRecordsDir(dir, stateDir string) error {
	return WriteFileAtomic(filepath.Join(stateDir, RecordsDirFile), []byte(dir+"\n"), 0o600)
}
