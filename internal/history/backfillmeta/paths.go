package backfillmeta

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	historyDir  = "history"
	JobFile     = "backfill.json"
	JobLockFile = "backfill.lock"
	IntentFile  = "upload.intent"
	LockFile    = "upload.lock"
	DBFile      = "history.db"
)

func Root(stateDir, account, profile string) (string, error) {
	if stateDir == "" {
		return "", errors.New("history backfill requires a state directory")
	}
	if !validSegment(account) {
		return "", fmt.Errorf("invalid history account %q", account)
	}
	if !validSegment(profile) {
		return "", fmt.Errorf("invalid history profile %q", profile)
	}
	return filepath.Join(stateDir, historyDir, "@"+account, profile), nil
}

func DBPath(stateDir, account, profile string) (string, error) {
	root, err := Root(stateDir, account, profile)
	if err != nil {
		return "", err
	}
	return filepath.Join(root, DBFile), nil
}

func validSegment(seg string) bool {
	return seg != "" &&
		seg == filepath.Base(seg) &&
		!strings.HasPrefix(seg, ".") &&
		!strings.ContainsAny(seg, `/\`)
}

func ensureRoot(stateDir, account, profile string) (string, error) {
	root, err := Root(stateDir, account, profile)
	if err != nil {
		return "", err
	}
	return root, os.MkdirAll(root, 0o700)
}
