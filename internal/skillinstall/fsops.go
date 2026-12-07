package skillinstall

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/ui/output"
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

const (
	staleTempDirAge    = time.Hour
	backupTargetFile   = "target"
	maxBackupTargetLen = 128
)

func emitWarning(warn io.Writer, format string, args ...any) {
	if warn == nil {
		return
	}
	_, _ = fmt.Fprintf(warn, "warning: "+format+"\n", args...)
}

func resolveBackupTargetSkill(backupDir, oldDir, fallbackSkillName string) (string, bool) {
	targetPath := filepath.Join(backupDir, backupTargetFile)
	if info, err := os.Lstat(targetPath); err == nil && info.Mode().IsRegular() && info.Size() <= maxBackupTargetLen {
		if raw, err := os.ReadFile(targetPath); err == nil {
			name := strings.TrimSpace(string(raw))
			if isValidSkillSlug(name) {
				return name, true
			}
		}
	}
	if fallbackSkillName != "" {
		if _, ok := agents.ReadManagedSkillMetadata(oldDir, fallbackSkillName); ok {
			return fallbackSkillName, true
		}
	}
	metaPath := filepath.Join(oldDir, agents.ManagedSkillMetadataFile)
	if info, err := os.Lstat(metaPath); err == nil && info.Mode().IsRegular() && info.Size() <= maxSkillMetadataBytes {
		if raw, err := os.ReadFile(metaPath); err == nil {
			var meta agents.ManagedSkillMetadata
			if json.Unmarshal(raw, &meta) == nil && isValidSkillSlug(meta.SkillName) {
				if _, ok := agents.ReadManagedSkillMetadata(oldDir, meta.SkillName); ok {
					return meta.SkillName, true
				}
			}
		}
	}
	return "", false
}

func recoverStaleBackups(skillsDir, skillName string, now time.Time, warn io.Writer) {
	entries, err := os.ReadDir(skillsDir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, agents.ManagedSkillTempPrefix+"backup-") {
			continue
		}
		full := filepath.Join(skillsDir, name)
		info, err := os.Lstat(full)
		if err != nil || !info.IsDir() || now.Sub(info.ModTime()) < staleTempDirAge {
			continue
		}
		oldDir := filepath.Join(full, "old")
		oldInfo, oldErr := os.Lstat(oldDir)
		if oldErr != nil || !oldInfo.IsDir() || oldInfo.Mode()&os.ModeSymlink != 0 {
			continue
		}
		targetSkill, ok := resolveBackupTargetSkill(full, oldDir, skillName)
		if !ok {
			emitWarning(warn, "preserving unidentifiable stale skill backup at %s", output.TildePath(oldDir))
			continue
		}
		dest := filepath.Join(skillsDir, targetSkill)
		_, statErr := os.Lstat(dest)
		if errors.Is(statErr, os.ErrNotExist) {
			if err := os.Rename(oldDir, dest); err != nil {
				emitWarning(warn, "could not restore stale backup %s to %s: %v", output.TildePath(oldDir), output.TildePath(dest), err)
				continue
			}
			if err := removeAllWritable(full); err != nil {
				emitWarning(warn, "restored %s but could not remove empty backup directory %s: %v", output.TildePath(dest), output.TildePath(full), err)
			}
		} else if statErr != nil {
			emitWarning(warn, "could not inspect %s while checking stale backup %s: %v", output.TildePath(dest), output.TildePath(full), statErr)
		}
	}
}

func cleanupStaleTempDirs(skillsDir, skillName string, now time.Time, warn io.Writer) {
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
		if strings.HasPrefix(name, agents.ManagedSkillTempPrefix+"stage-") {
			if err := removeAllWritable(full); err != nil {
				emitWarning(warn, "could not remove stale staging directory %s: %v", output.TildePath(full), err)
			}
			continue
		}
		if strings.HasPrefix(name, agents.ManagedSkillTempPrefix+"backup-") {
			oldDir := filepath.Join(full, "old")
			oldInfo, oldErr := os.Lstat(oldDir)
			if errors.Is(oldErr, os.ErrNotExist) {
				if err := removeAllWritable(full); err != nil {
					emitWarning(warn, "could not remove empty stale backup directory %s: %v", output.TildePath(full), err)
				}
				continue
			}
			if oldErr != nil || !oldInfo.IsDir() || oldInfo.Mode()&os.ModeSymlink != 0 {
				continue
			}
			targetSkill, ok := resolveBackupTargetSkill(full, oldDir, skillName)
			if !ok {
				continue
			}
			dest := filepath.Join(skillsDir, targetSkill)
			if _, statErr := os.Lstat(dest); statErr == nil {
				if err := removeAllWritable(full); err != nil {
					emitWarning(warn, "could not remove stale backup directory %s: %v", output.TildePath(full), err)
				}
			}
		}
	}
}
