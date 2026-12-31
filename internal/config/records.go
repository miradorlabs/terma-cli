package config

import (
	"errors"
	"fmt"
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
	if here, err := filepath.Abs(dir); err == nil && here == recorded {
		return recorded, nil
	}
	if _, err := os.Stat(filepath.Join(recorded, SetupDir)); err != nil {
		return dir, fmt.Errorf("%s names the folder that holds it: %w", filepath.Join(stateDir, RecordsDirFile), err)
	}
	return recorded, nil
}

func SaveRecordsDir(dir, stateDir string) error {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	return WriteFileAtomic(filepath.Join(stateDir, RecordsDirFile), []byte(dir+"\n"), 0o600)
}
