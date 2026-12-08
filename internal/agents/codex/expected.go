package codex

import (
	"cmp"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/session"
)

var codexExpectedDir = hookrun.AgentStateDir(name, "expected")

type expectedCall struct {
	Root  string                `json:"root"`
	Files map[string]*fileState `json:"files"`
}

type fileState struct {
	Size    int64     `json:"size"`
	ModTime time.Time `json:"mod_time"`
}

func statFile(path string) *fileState {
	info, err := os.Stat(path)
	if err != nil {
		return nil
	}
	return &fileState{Size: info.Size(), ModTime: info.ModTime()}
}

func (s *fileState) same(t *fileState) bool {
	if s == nil || t == nil {
		return s == t
	}
	return s.Size == t.Size && s.ModTime.Equal(t.ModTime)
}

func expect(e hookrun.Env, r *hookrun.Repo, sess session.Session, held map[string]bool, files []string) {
	call := expectedCall{Root: r.Root, Files: map[string]*fileState{}}
	for _, f := range files {
		if !held[f] {
			call.Files[f] = statFile(filepath.Join(r.Root, filepath.FromSlash(f)))
		}
	}
	if len(call.Files) == 0 {
		return
	}
	dir := filepath.Join(e.StateDir, codexExpectedDir)
	b, err := json.Marshal(call)
	if err == nil {
		err = os.MkdirAll(dir, 0o700)
	}
	if err == nil {
		var f *os.File
		if f, err = os.CreateTemp(dir, hookrun.EvidenceID(sess.ID)+".*.json"); err == nil {
			_, err = f.Write(b)
			err = cmp.Or(err, f.Close())
		}
	}
	if err != nil {
		e.Logf("codex expected files: %v", err)
	}
}

func settleExpected(e hookrun.Env, r *hookrun.Repo, sessionID string) {
	dir := filepath.Join(e.StateDir, codexExpectedDir)
	paths, _ := filepath.Glob(filepath.Join(dir, hookrun.EvidenceID(sessionID)+".*.json"))
	same := map[string]bool{}
	var settled []string
	for _, p := range paths {
		var call expectedCall
		b, err := os.ReadFile(p)
		if err == nil && json.Unmarshal(b, &call) == nil && call.Root != r.Root {
			continue
		}
		for f, before := range call.Files {
			unchanged := before.same(statFile(filepath.Join(r.Root, filepath.FromSlash(f))))
			if prior, seen := same[f]; !seen || prior {
				same[f] = unchanged
			}
		}
		settled = append(settled, p)
	}
	var unchanged []string
	for f, ok := range same {
		if ok {
			unchanged = append(unchanged, f)
		}
	}
	if len(unchanged) > 0 {
		if err := r.Store.Consume(session.Key{Tool: codexTool, ID: sessionID}, unchanged); err != nil {
			e.Logf("codex expected files: %v", err)
			if errors.Is(err, session.ErrBusy) {
				return
			}
		}
	}
	for _, p := range settled {
		_ = os.Remove(p)
	}
}

func heldFiles(r *hookrun.Repo, k session.Key) map[string]bool {
	held := map[string]bool{}
	manifests, _ := r.Store.Manifests()
	for _, m := range manifests {
		if m.Key() == k {
			for f := range m.Files {
				held[f] = true
			}
		}
	}
	return held
}
