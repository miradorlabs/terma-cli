package codex

import (
	"cmp"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"time"
	"unicode/utf8"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/session"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

const (
	codexTitleMaxText          = 256
	codexPostToolTitleInterval = 30 * time.Second
)

type codexTitleState struct {
	Hash      string    `json:"hash,omitempty"`
	UpdatedAt time.Time `json:"updated_at"`
	CheckedAt time.Time `json:"checked_at,omitempty"`
}

func captureCodexTitle(ctx context.Context, e hookrun.Env, r *hookrun.Repo, in *codexHookInput, collected bool) {
	captureCodexTitleWithThrottle(ctx, e, r, in, collected, false)
}

func captureCodexTitleThrottled(ctx context.Context, e hookrun.Env, r *hookrun.Repo, in *codexHookInput, collected bool) {
	captureCodexTitleWithThrottle(ctx, e, r, in, collected, true)
}

func captureCodexTitleWithThrottle(ctx context.Context, e hookrun.Env, r *hookrun.Repo, in *codexHookInput, collected, throttled bool) {
	if !collected || e.Spool == nil || !session.ValidID(in.SessionID) || !repliesConsented(e.Consent(r)) {
		return
	}
	dir := filepath.Join(e.StateDir, codexTitleStateDir)
	path := filepath.Join(dir, hookrun.EvidenceID(in.SessionID)+".json")
	if os.MkdirAll(dir, 0o700) != nil {
		return
	}
	unlock, err := hookrun.LockEvidence(path + ".lock")
	if err != nil {
		return
	}
	defer unlock()
	var last codexTitleState
	b, readErr := os.ReadFile(path)
	if readErr == nil && json.Unmarshal(b, &last) != nil {
		last = codexTitleState{}
	}
	now := e.Time()
	if throttled && !last.CheckedAt.IsZero() && !now.Before(last.CheckedAt) && now.Sub(last.CheckedAt) < codexPostToolTitleInterval {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, codexCaptureTimeout)
	defer cancel()
	title, found, err := readThreadTitle(ctx, in.SessionID)
	if err != nil {
		e.Logf("codex title: %v", err)
		return
	}
	saveChecked := func(state codexTitleState) {
		state.CheckedAt = now
		if b, err := json.Marshal(state); err == nil {
			if err := hookrun.WriteState(path, b); err != nil {
				e.Logf("title state: %v", err)
			}
		}
		if os.IsNotExist(readErr) {
			hookrun.PruneState(dir, now.Add(-spool.MaxAge))
		}
	}
	if !found {
		if throttled {
			saveChecked(last)
		}
		return
	}
	text := truncateRunes(title.Name, codexTitleMaxText)
	hash := hookrun.EvidenceID(text)
	if (last.Hash != "" && hash == last.Hash) || (last.Hash == "" && !last.UpdatedAt.IsZero() && title.UpdatedAt.Equal(last.UpdatedAt)) {
		if throttled {
			saveChecked(last)
		}
		return
	}
	attrs := map[string]any{
		semconv.GenAIMainAgentNameKey: codexTool, semconv.TermaEvidenceSourceKey: cmp.Or(title.Source, sourceCodexSessionIndex),
		semconv.TermaSessionTitleKey: text, hookrun.AttrProjectID: r.ProjectID,
	}
	at := now
	if !title.UpdatedAt.IsZero() && !title.UpdatedAt.After(at) {
		at = title.UpdatedAt
	}
	if err := e.Spool.Append(e.Routed(r, spool.Event{Time: at, Name: semconv.TermaSessionTitleEvent, SessionID: in.SessionID, Repository: r.Repository, Global: e.Policy.Global(), Attrs: attrs})); err != nil {
		e.Logf("codex title: %v", err)
		return
	}
	saveChecked(codexTitleState{Hash: hash, UpdatedAt: title.UpdatedAt})
}

func truncateRunes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
