package muse

import (
	"context"
	"encoding/hex"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/harness"
	"github.com/miradorlabs/terma-cli/internal/session"
)

const (
	minimumVersion  = "1.4.25"
	sessionEnv      = "MUSE_SESSION_ID"
	maxScannedDays  = 365
	museDataDirName = "muse"
)

func detect(ctx context.Context) harness.Detection {
	return harness.DetectBinary(ctx, "muse", harness.SemverRE)
}

func tooOld(version string) bool {
	found, ok := parseVersion(version)
	if !ok {
		return false
	}
	minimum, _ := parseVersion(minimumVersion)
	return slices.Compare(found, minimum) < 0
}

func parseVersion(v string) ([]int, bool) {
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	if i := strings.IndexAny(v, "-+ "); i >= 0 {
		v = v[:i]
	}
	parts := make([]int, 3)
	for i, s := range strings.SplitN(v, ".", 3) {
		n, err := strconv.Atoi(s)
		if err != nil {
			if i == 0 {
				return nil, false
			}
			break
		}
		parts[i] = n
	}
	return parts, true
}

func sessionsRoot(getenv func(string) string) (string, bool) {
	dir := ""
	if getenv != nil {
		dir = getenv("XDG_DATA_HOME")
	}
	if !filepath.IsAbs(dir) {
		home, err := os.UserHomeDir()
		if err != nil || home == "" {
			return "", false
		}
		dir = filepath.Join(home, ".local", "share")
	}
	return filepath.Join(dir, museDataDirName, "sessions"), true
}

func uuidTime(id string) (time.Time, bool) {
	hexed := strings.ReplaceAll(id, "-", "")
	if len(hexed) != 32 || hexed[12] != '7' {
		return time.Time{}, false
	}
	b, err := hex.DecodeString(hexed[:12])
	if err != nil {
		return time.Time{}, false
	}
	var ms int64
	for _, x := range b {
		ms = ms<<8 | int64(x)
	}
	return time.UnixMilli(ms), true
}

func dayDir(root string, t time.Time) string {
	t = t.Local()
	return filepath.Join(root, t.Format("2006"), t.Format("01"), t.Format("02"))
}

func sessionLogIn(day, id string) (string, bool) {
	dir := filepath.Join(day, id)
	if info, err := os.Lstat(dir); err != nil || !info.IsDir() {
		return "", false
	}
	path := filepath.Join(dir, sessionFile)
	if info, err := os.Lstat(path); err != nil || !info.Mode().IsRegular() {
		return "", false
	}
	return path, true
}

func validCached(path, id string) bool {
	if path == "" || filepath.Base(path) != sessionFile || filepath.Base(filepath.Dir(path)) != id {
		return false
	}
	info, err := os.Lstat(path)
	return err == nil && info.Mode().IsRegular()
}

func locateSession(id, cached string, getenv func(string) string) (string, bool) {
	if !session.ValidID(id) {
		return "", false
	}
	if validCached(cached, id) {
		return cached, true
	}
	root, ok := sessionsRoot(getenv)
	if !ok {
		return "", false
	}
	if t, ok := uuidTime(id); ok {
		for _, d := range []int{0, -1, 1} {
			if path, ok := sessionLogIn(dayDir(root, t.AddDate(0, 0, d)), id); ok {
				return path, true
			}
		}
	}
	scanned := 0
	for _, day := range newestDays(root) {
		if scanned++; scanned > maxScannedDays {
			break
		}
		if path, ok := sessionLogIn(day, id); ok {
			return path, true
		}
	}
	return "", false
}

func newestDays(root string) []string {
	var out []string
	for _, y := range sortedDirs(root, 4) {
		for _, m := range sortedDirs(y, 2) {
			for _, d := range sortedDirs(m, 2) {
				out = append(out, d)
				if len(out) >= maxScannedDays {
					return out
				}
			}
		}
	}
	return out
}

func sortedDirs(dir string, width int) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, ent := range entries {
		name := ent.Name()
		if !ent.IsDir() || len(name) != width || strings.Trim(name, "0123456789") != "" {
			continue
		}
		out = append(out, filepath.Join(dir, name))
	}
	slices.Sort(out)
	slices.Reverse(out)
	return out
}
