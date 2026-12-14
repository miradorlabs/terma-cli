package backfillmeta

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	Dir         = "history"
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
	return ProfileDir(stateDir, account, profile, "history")
}

func ProfileDir(stateDir, account, profile, label string) (string, error) {
	if stateDir == "" {
		return "", fmt.Errorf("%s requires a state directory", label)
	}
	if !ValidSegment(account) {
		return "", fmt.Errorf("invalid %s account %q", label, account)
	}
	if !ValidSegment(profile) {
		return "", fmt.Errorf("invalid %s profile %q", label, profile)
	}
	return filepath.Abs(filepath.Join(stateDir, Dir, "@"+account, profile))
}

func DBPath(stateDir, account, profile string) (string, error) {
	root, err := Root(stateDir, account, profile)
	if err != nil {
		return "", err
	}
	return filepath.Join(root, DBFile), nil
}

func ValidSegment(seg string) bool {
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
