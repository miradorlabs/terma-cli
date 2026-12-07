package skillinstall

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
)

func canonicalDirKey(cleanDir string) string {
	if resolved, err := filepath.EvalSymlinks(cleanDir); err == nil {
		return filepath.Clean(resolved)
	}
	var suffix []string
	cur := cleanDir
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return cleanDir
		}
		suffix = append(suffix, filepath.Base(cur))
		if resolved, err := filepath.EvalSymlinks(parent); err == nil {
			parts := make([]string, 0, len(suffix)+1)
			parts = append(parts, filepath.Clean(resolved))
			for i := len(suffix) - 1; i >= 0; i-- {
				parts = append(parts, suffix[i])
			}
			return filepath.Clean(filepath.Join(parts...))
		}
		cur = parent
	}
}

func removeAllWritable(root string) error {
	err := os.RemoveAll(root)
	if err == nil {
		return nil
	}
	_ = filepath.WalkDir(root, func(p string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if d.IsDir() {
			_ = os.Chmod(p, 0o700)
		} else if d.Type().IsRegular() {
			_ = os.Chmod(p, 0o600)
		}
		return nil
	})
	return os.RemoveAll(root)
}

const staleTempDirAge = time.Hour

func sweepStaleTempDirs(skillsDir, skillName string, now time.Time) {
	entries, err := os.ReadDir(skillsDir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, agents.ManagedSkillTempPrefix) {
			continue
		}
		full := filepath.Join(skillsDir, name)
		info, err := os.Lstat(full)
		if err != nil || !info.IsDir() || now.Sub(info.ModTime()) < staleTempDirAge {
			continue
		}
		if strings.HasPrefix(name, agents.ManagedSkillTempPrefix+"backup-") {
			oldDir := filepath.Join(full, "old")
			dest := filepath.Join(skillsDir, skillName)
			if _, statErr := os.Lstat(dest); errors.Is(statErr, os.ErrNotExist) {
				if _, ok := agents.ReadManagedSkillMetadata(oldDir, skillName); ok {
					if os.Rename(oldDir, dest) == nil {
						_ = removeAllWritable(full)
					}
				}
			}
			continue
		}
		if strings.HasPrefix(name, agents.ManagedSkillTempPrefix+"stage-") {
			_ = removeAllWritable(full)
		}
	}
}
