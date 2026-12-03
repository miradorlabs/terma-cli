package harness

import (
	"errors"
	"io/fs"
	"os"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
)

const (
	SettingsMode fs.FileMode = 0o600
)

func BackupFile(writePath string, existed, replace bool) (string, error) {
	if !existed {
		return "", nil
	}
	path := writePath + ".terma.bak"
	if _, err := os.Stat(path); err == nil {
		if !replace {
			return path, nil
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}

	data, err := os.ReadFile(writePath)
	if err != nil {
		return "", err
	}
	if err := config.WriteFileAtomic(path, data, SettingsMode); err != nil {
		return "", err
	}
	return path, nil
}

const RecordLockWait = 5 * time.Second
