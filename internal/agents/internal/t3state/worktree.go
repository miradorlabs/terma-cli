package t3state

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"

	"github.com/miradorlabs/terma-cli/internal/sqliteread"
)

type WorktreeWitness struct {
	Source string
	ID     string
	Linked bool
}

type nativeSession struct {
	provider string
	id       string
}

type worktree struct {
	path    string
	project string
	root    string
}

type worktreeIndex struct {
	sessions map[nativeSession]worktree
	owners   map[string]string
}

var worktreeCache = sqliteread.NewSnapshotCache[worktreeIndex](t3MaxCachedDBPaths)

func IsWorktreePath(cwd string) bool {
	path := DefaultDBPath()
	return path != "" && filepath.IsAbs(cwd) && filepath.Clean(cwd) == cwd &&
		filepath.Dir(filepath.Dir(cwd)) == filepath.Join(filepath.Dir(filepath.Dir(path)), "worktrees")
}

func WorktreeWorkspace(ctx context.Context, source, sessionID, cwd string, witnesses []WorktreeWitness) string {
	var provider string
	switch source {
	case "claude":
		provider = "claudeAgent"
	case "opencode":
		provider = "opencode"
	default:
		return ""
	}
	path := DefaultDBPath()
	parent := filepath.Dir(cwd)
	if sessionID == "" || !IsWorktreePath(cwd) {
		return ""
	}
	if realParent, err := filepath.EvalSymlinks(parent); err != nil || realParent != parent {
		return ""
	}
	if _, err := os.Lstat(cwd); !errors.Is(err, os.ErrNotExist) {
		return ""
	}
	index, exists, err := worktreeCache.GetOrLoad(ctx, path, true, func(ctx context.Context) (worktreeIndex, error) {
		var out worktreeIndex
		err := sqliteread.ReadRetry(ctx, path, readRetries, readRetryBackoff, func(tx *sql.Tx) error {
			var err error
			out, err = readWorktrees(ctx, tx)
			return err
		})
		if err != nil && ctx.Err() == nil && !errors.Is(err, sqliteread.ErrChanged) {
			return worktreeIndex{}, nil
		}
		return out, err
	})
	if err != nil || !exists {
		return ""
	}
	w := index.sessions[nativeSession{provider, sessionID}]
	if w.path != cwd || w.project == "" || index.owners[cwd] != w.project ||
		!filepath.IsAbs(w.root) || filepath.Base(w.root) != filepath.Base(parent) {
		return ""
	}
	for _, obs := range witnesses {
		if obs.Linked && obs.Source == source && obs.ID == sessionID {
			return w.root
		}
		if obs.ID != sessionID && (obs.Source == "codex" || obs.Source == "grok") &&
			index.sessions[nativeSession{obs.Source, obs.ID}] == w {
			return w.root
		}
	}
	return ""
}

func readWorktrees(ctx context.Context, tx *sql.Tx) (worktreeIndex, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT pt.provider,
		       CASE WHEN length(CAST(pt.payload_json AS BLOB)) <= ?1
		            THEN json_extract(pt.payload_json, '$.nativeThreadRef.nativeId') END,
		       CASE WHEN length(CAST(t.payload_json AS BLOB)) <= ?1
		            THEN json_extract(t.payload_json, '$.worktreePath') END,
		       t.project_id, p.workspace_root,
		       length(CAST(pt.payload_json AS BLOB)) > ?1 OR length(CAST(t.payload_json AS BLOB)) > ?1
		FROM orchestration_v2_projection_threads t
		LEFT JOIN orchestration_v2_projection_provider_threads pt ON pt.thread_id = t.thread_id
		LEFT JOIN projection_projects p ON p.project_id = t.project_id AND p.deleted_at IS NULL
		WHERE t.deleted_at IS NULL
		LIMIT ?2
	`, t3PayloadMaxBytes, t3SnapshotMaxRows+1)
	if err != nil {
		return worktreeIndex{}, err
	}
	index := worktreeIndex{sessions: make(map[nativeSession]worktree), owners: make(map[string]string)}
	for n := 0; rows.Next(); n++ {
		if n >= t3SnapshotMaxRows {
			_ = rows.Close()
			return worktreeIndex{}, errors.New("too many T3 worktree bindings")
		}
		var provider, id, path, project, root sql.NullString
		var oversized sql.NullBool
		if err := rows.Scan(&provider, &id, &path, &project, &root, &oversized); err != nil {
			_ = rows.Close()
			return worktreeIndex{}, err
		}
		if oversized.Bool {
			_ = rows.Close()
			return worktreeIndex{}, errors.New("oversized T3 worktree projection")
		}
		w := worktree{path.String, project.String, root.String}
		if prev, known := index.owners[w.path]; known && prev != w.project {
			index.owners[w.path] = ""
		} else {
			index.owners[w.path] = w.project
		}
		key := nativeSession{provider.String, id.String}
		if prev, known := index.sessions[key]; known && prev != w {
			w = worktree{}
		}
		index.sessions[key] = w
	}
	return index, sqliteread.CloseRows(rows)
}
