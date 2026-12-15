package t3state

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"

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
	thread  string
	path    string
	project string
	root    string
}

type worktreeIndex struct {
	sessions       map[nativeSession]worktree
	owners         map[string]string
	deletedNative  map[string]bool
	nativeSessions map[string]map[nativeSession]bool
}

var worktreeCache = sqliteread.NewSnapshotCache[worktreeIndex](t3MaxCachedDBPaths)

func IsWorktreePath(cwd string) bool {
	path := DefaultDBPath()
	return path != "" && filepath.IsAbs(cwd) && filepath.Clean(cwd) == cwd &&
		filepath.Dir(filepath.Dir(cwd)) == filepath.Join(filepath.Dir(filepath.Dir(path)), "worktrees")
}

func WorktreeWorkspace(ctx context.Context, source, sessionID, cwd string, witnesses []WorktreeWitness) string {
	if source != "claude" && source != "opencode" {
		return ""
	}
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
	w, index, ok := worktreeBinding(ctx, source, sessionID, cwd)
	if !ok || w.root == "" || index.deletedNative == nil || index.deletedNative[cwd] {
		return ""
	}
	required := index.nativeSessions[cwd]
	matched := make(map[nativeSession]bool)
	linked := false
	for _, obs := range witnesses {
		if obs.Linked && obs.Source == source && obs.ID == sessionID {
			linked = true
		}
		key := nativeSession{obs.Source, obs.ID}
		other := index.sessions[key]
		if obs.ID != "" && obs.ID != sessionID && required[key] && other.path == cwd && other.project == w.project && other.root == w.root {
			linked = linked || other.thread == w.thread
			matched[key] = true
		}
	}
	if linked && len(matched) == len(required) {
		return w.root
	}
	return ""
}

func CheckWorktreePath(ctx context.Context, source, sessionID, cwd string) (string, bool) {
	path := DefaultDBPath()
	if path == "" {
		return "", false
	}
	dir := filepath.Join(filepath.Dir(filepath.Dir(path)), "worktrees")
	rel, err := filepath.Rel(dir, cwd)
	if err != nil || !filepath.IsLocal(rel) {
		return "", true
	}
	parts := strings.SplitN(rel, string(filepath.Separator), 3)
	if len(parts) < 2 {
		return "", false
	}
	root := filepath.Join(dir, parts[0], parts[1])
	_, index, ok := worktreeBinding(ctx, source, sessionID, root)
	return root, ok && index.deletedNative != nil && !index.deletedNative[root] && len(index.nativeSessions[root]) == 0
}

func worktreeBinding(ctx context.Context, source, sessionID, cwd string) (worktree, worktreeIndex, bool) {
	index := loadWorktrees(ctx)
	if index.sessions == nil || sessionID == "" {
		return worktree{}, worktreeIndex{}, false
	}
	if source == "claude" {
		source = "claudeAgent"
	}
	w, bound := index.sessions[nativeSession{source, sessionID}]
	owner, claimed := index.owners[cwd]
	if !bound && !claimed {
		return worktree{}, index, true
	}
	return w, index, w.thread != "" && w.path == cwd && w.project != "" && owner == w.project &&
		filepath.IsAbs(w.root) && filepath.Base(w.root) == filepath.Base(filepath.Dir(cwd))
}

func RecoveryCandidate(ctx context.Context) func(source, id string) bool {
	index := loadWorktrees(ctx)
	return func(source, id string) bool {
		switch source {
		case "claude":
			source = "claudeAgent"
		case "opencode":
		default:
			return false
		}
		w := index.sessions[nativeSession{source, id}]
		return w.path != ""
	}
}

func loadWorktrees(ctx context.Context) worktreeIndex {
	path := DefaultDBPath()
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
		return worktreeIndex{}
	}
	return index
}

func readWorktrees(ctx context.Context, tx *sql.Tx) (worktreeIndex, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT t.thread_id, pt.provider,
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
	index := worktreeIndex{sessions: make(map[nativeSession]worktree), owners: make(map[string]string), deletedNative: make(map[string]bool), nativeSessions: make(map[string]map[nativeSession]bool)}
	for n := 0; rows.Next(); n++ {
		if n >= t3SnapshotMaxRows {
			_ = rows.Close()
			return worktreeIndex{}, errors.New("too many T3 worktree bindings")
		}
		var thread, provider, id, path, project, root sql.NullString
		var oversized sql.NullBool
		if err := rows.Scan(&thread, &provider, &id, &path, &project, &root, &oversized); err != nil {
			_ = rows.Close()
			return worktreeIndex{}, err
		}
		if oversized.Bool {
			_ = rows.Close()
			return worktreeIndex{}, errors.New("oversized T3 worktree projection")
		}
		w := worktree{thread.String, path.String, project.String, root.String}
		if prev, known := index.owners[w.path]; known && prev != w.project {
			index.owners[w.path] = ""
		} else {
			index.owners[w.path] = w.project
		}
		key := nativeSession{provider.String, id.String}
		if provider.String == "codex" || provider.String == "grok" {
			if index.nativeSessions[w.path] == nil {
				index.nativeSessions[w.path] = make(map[nativeSession]bool)
			}
			index.nativeSessions[w.path][key] = true
		}
		if prev, known := index.sessions[key]; known && prev != w {
			w = worktree{}
		}
		index.sessions[key] = w
	}
	if err := sqliteread.CloseRows(rows); err != nil {
		return worktreeIndex{}, err
	}
	if !includeDeletedNativePaths(ctx, tx, index.deletedNative) {
		index.deletedNative = nil
	}
	return index, nil
}

func includeDeletedNativePaths(ctx context.Context, tx *sql.Tx, paths map[string]bool) bool {
	rows, err := tx.QueryContext(ctx, `
		SELECT CASE WHEN length(CAST(t.payload_json AS BLOB)) <= ?1
		            THEN json_extract(t.payload_json, '$.worktreePath') END,
		       length(CAST(t.payload_json AS BLOB)) > ?1
		FROM orchestration_v2_projection_threads t
		JOIN orchestration_v2_projection_provider_threads pt ON pt.thread_id = t.thread_id
		WHERE t.deleted_at IS NOT NULL AND pt.provider IN ('codex', 'grok')
		LIMIT ?2
	`, t3PayloadMaxBytes, t3SnapshotMaxRows+1)
	if err != nil {
		return false
	}
	for n := 0; rows.Next(); n++ {
		var path sql.NullString
		var oversized bool
		if n >= t3SnapshotMaxRows || rows.Scan(&path, &oversized) != nil || oversized {
			_ = rows.Close()
			return false
		}
		paths[path.String] = true
	}
	return sqliteread.CloseRows(rows) == nil
}
