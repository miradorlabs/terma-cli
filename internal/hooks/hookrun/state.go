package hookrun

import (
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/flock"
	"github.com/miradorlabs/terma-cli/internal/project"
	"github.com/miradorlabs/terma-cli/internal/session"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

const fundingStateDir = "funding"

const AgentsDir = "agents"

func AgentStateDir(agent, kind string) string { return filepath.Join(AgentsDir, agent, kind) }

const SnapshotStateRetention = 48 * time.Hour

const (
	observationLockWait = time.Second
	observationLockPoll = 10 * time.Millisecond
)

func WriteState(path string, data []byte) error {
	return config.WriteFileAtomicNoSync(path, data, 0o600)
}

func EvidenceID(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }

const QuotaHeartbeat = 10 * time.Minute

func PruneState(dir string, before time.Time) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	var locks []string
	for _, ent := range entries {
		info, err := ent.Info()
		if err != nil || ent.IsDir() || !info.ModTime().Before(before) {
			continue
		}
		switch name := ent.Name(); {
		case strings.HasSuffix(name, ".json"):
			pruneData(filepath.Join(dir, name), before)
		case strings.HasPrefix(name, config.TempPrefix):
			_ = os.Remove(filepath.Join(dir, name))
		case strings.HasSuffix(name, ".json.lock"):
			locks = append(locks, filepath.Join(dir, name))
		}
	}
	for _, lock := range locks {
		if _, err := os.Lstat(lock); err != nil {
			continue
		}
		if _, err := os.Lstat(strings.TrimSuffix(lock, ".lock")); !os.IsNotExist(err) {
			continue
		}
		unlock, err := LockEvidence(lock)
		if err != nil {
			continue
		}
		flock.Remove(lock, unlock)
	}
}

func pruneData(path string, before time.Time) {
	unlock, err := LockEvidence(path + ".lock")
	if err != nil {
		return
	}
	if info, err := os.Stat(path); err == nil && info.ModTime().Before(before) {
		_ = os.Remove(path)
	}
	if _, err := os.Lstat(path); os.IsNotExist(err) {
		flock.Remove(path+".lock", unlock)
		return
	}
	unlock()
}

const (
	legacyTurnStateDir = "turns"
	legacyRunsStateDir = "runs"
)

var StateDirs = []string{fundingStateDir, legacyTurnStateDir, legacyRunsStateDir}

func Sweep(dir string, now time.Time) {
	cutoff := now.Add(-spool.MaxAge)
	for _, d := range StateDirs {
		PruneState(filepath.Join(dir, d), cutoff)
	}
	sweepAgentState(filepath.Join(dir, AgentsDir), cutoff)
	workspaces := filepath.Join(dir, project.WorkspacesDir)
	stores, _ := os.ReadDir(workspaces)
	for _, d := range stores {
		if d.IsDir() {
			root := filepath.Join(workspaces, d.Name())
			session.Open(root).Retire(now.Add(-ManifestRetention))
			_ = os.Remove(root)
		}
	}
}

func sweepAgentState(root string, before time.Time) {
	info, err := os.Lstat(root)
	if err != nil || !info.IsDir() {
		return
	}
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return nil
		}
		if path != root {
			PruneState(path, before)
		}
		return nil
	})
}
