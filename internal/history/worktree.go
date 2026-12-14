package history

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/gitx"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

type worktreeOrigin struct {
	remote    string
	witnesses []agents.WorktreeWitness
}

func worktreeOrigins(ctx context.Context, opts Options) map[string]worktreeOrigin {
	path, err := DBPath(opts.StateDir, opts.Account, opts.Profile)
	if err != nil {
		return nil
	}
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return map[string]worktreeOrigin{}
	}
	if !dbExists(path) {
		return nil
	}
	var out map[string]worktreeOrigin
	err = readLedger(ctx, path, func(tx *sql.Tx) error {
		if err := checkMeta(ctx, tx, opts.Account, opts.Profile); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `
			SELECT source_system, session_id, CASE WHEN length(CAST(segments_json AS BLOB)) <= ?2 THEN segments_json END FROM scan_cache
			WHERE parser_version = ?1 AND (instr(segments_json, '"fallback_repo_url"') OR instr(segments_json, '"worktree_remote"'))
		`, scanCacheParserVersion, 4<<20)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		out = make(map[string]worktreeOrigin)
		count := 0
		for rows.Next() {
			var source, id string
			var raw []byte
			if err := rows.Scan(&source, &id, &raw); err != nil {
				return err
			}
			var segs []cachedSegment
			if err := json.Unmarshal(raw, &segs); err != nil {
				return err
			}
			for _, seg := range segs {
				if seg.FallbackRepoURL == "" && seg.WorktreeRemote == "" {
					continue
				}
				if filepath.Base(filepath.Dir(filepath.Dir(seg.Cwd))) != "worktrees" {
					continue
				}
				count++
				if count > 65536 {
					return errors.New("too many worktree observations")
				}
				origin, seen := out[seg.Cwd]
				remote := seg.WorktreeRemote
				if remote == "" {
					remote = seg.FallbackRepoURL
				}
				if seg.UnverifiedRepo || seg.ExpectedOutsideGit || seg.RecordCount <= 0 || id == "" ||
					seen && origin.remote != remote || seg.FallbackRepoURL != "" && seg.FallbackRepoURL != remote {
					out[seg.Cwd] = worktreeOrigin{}
					continue
				}
				origin.remote = remote
				origin.witnesses = append(origin.witnesses, agents.WorktreeWitness{Source: source, ID: id, Linked: seg.WorktreeRemote != ""})
				out[seg.Cwd] = origin
			}
		}
		return closeRows(rows)
	})
	if err != nil {
		return nil
	}
	return out
}

func (origin worktreeOrigin) verified(ctx context.Context, seg agents.HistorySegment) bool {
	if origin.remote == "" {
		return false
	}
	workspace := seg.WorktreeWorkspace(ctx, origin.witnesses)
	if workspace == "" {
		return false
	}
	if resolved, err := filepath.EvalSymlinks(workspace); err != nil || resolved != workspace {
		return false
	}
	root, gitDir, place := gitx.PlaceFolderFS(workspace)
	if place != gitx.InCheckout || root != workspace || gitDir != filepath.Join(root, ".git") || gitx.CommonDirFS(gitDir) != gitDir {
		return false
	}
	if fi, err := os.Lstat(filepath.Join(gitDir, "config")); err != nil || !fi.Mode().IsRegular() {
		return false
	}
	id, remote := gitx.OriginFS(gitDir)
	repo, valid := gitx.ParseOrigin(id)
	return valid && strings.EqualFold(repo.Name, filepath.Base(root)) && routing.Owner(id) != "" && sanitizeCachedRemote(remote) == origin.remote
}
