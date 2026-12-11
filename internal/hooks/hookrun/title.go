package hookrun

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"unicode/utf8"

	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/session"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

const TitleMaxBytes = 256

type titleState struct {
	Hash  string `json:"hash"`
	Route string `json:"route,omitempty"`
	Mixed bool   `json:"mixed,omitempty"`
}

func SpoolTitle(e Env, r *Repo, stateDir, sessionID string, attrs map[string]any, read func() (title string, found bool, err error)) {
	SpoolTitleWithSource(e, r, stateDir, sessionID, attrs, func() (string, string, bool, error) {
		title, found, err := read()
		return title, "", found, err
	})
}

func SpoolTitleWithSource(e Env, r *Repo, stateDir, sessionID string, attrs map[string]any, read func() (title, source string, found bool, err error)) {
	if e.Spool == nil || !session.ValidID(sessionID) {
		return
	}
	dir := filepath.Join(e.StateDir, stateDir)
	path := filepath.Join(dir, EvidenceID(sessionID)+".json")
	if os.MkdirAll(dir, 0o700) != nil {
		return
	}
	unlock, err := LockEvidence(path + ".lock")
	if err != nil {
		return
	}
	defer unlock()
	var last titleState
	b, readErr := os.ReadFile(path)
	if readErr == nil && json.Unmarshal(b, &last) != nil {
		last = titleState{}
	}
	if e.Routing != nil && (last.Mixed || (last.Route != "" && last.Route != r.RouteKey())) {
		if !last.Mixed {
			last.Mixed = true
			if b, err := json.Marshal(last); err == nil {
				_ = WriteState(path, b)
			}
		}
		return
	}
	title, source, found, err := read()
	if err != nil {
		e.Logf("title: %v", err)
		return
	}
	title = TruncateBytes(title, TitleMaxBytes)
	hash := EvidenceID(title)
	if !found || hash == last.Hash {
		return
	}
	out := maps.Clone(attrs)
	if out == nil {
		out = map[string]any{}
	}
	if source != "" {
		out[semconv.TermaEvidenceSourceKey] = source
	}
	out[semconv.TermaSessionTitleKey], out[AttrProjectID] = title, r.ProjectID
	if err := e.Spool.Append(e.Routed(r, spool.Event{Time: e.Time(), Name: semconv.TermaSessionTitleEvent, SessionID: sessionID, Repository: r.Repository, Global: e.Policy.Global(), Attrs: out})); err != nil {
		e.Logf("title: %v", err)
		return
	}
	next := titleState{Hash: hash}
	if e.Routing != nil {
		next.Route = r.RouteKey()
	}
	if b, err := json.Marshal(next); err == nil {
		if err := WriteState(path, b); err != nil {
			e.Logf("title state: %v", err)
		}
	}
	if os.IsNotExist(readErr) {
		PruneState(dir, e.Time().Add(-spool.MaxAge))
	}
}

func TruncateBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
