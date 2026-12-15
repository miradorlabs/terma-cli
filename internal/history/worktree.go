package history

import (
	"cmp"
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

const maxWorktreeObservations = 65536

func worktreeKey(cwd string) string {
	return "worktree:" + hashHex(cwd)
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
	var claims map[string]worktreeClaim
	err = readLedger(ctx, path, func(tx *sql.Tx) error {
		if err := checkMeta(ctx, tx, opts.Account, opts.Profile); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `
			SELECT source_system, session_id, parser_version = ?1,
			       CASE WHEN length(CAST(segments_json AS BLOB)) <= ?2 THEN segments_json END
			FROM scan_cache
			WHERE instr(segments_json, '"fallback_repo_url"') OR instr(segments_json, '"worktree_remote"')
		`, scanCacheParserVersion, 4<<20)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		out = make(map[string]worktreeOrigin)
		claims = make(map[string]worktreeClaim)
		count := 0
		for rows.Next() {
			var source, id string
			var raw []byte
			var current bool
			if err := rows.Scan(&source, &id, &current, &raw); err != nil {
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
				root := cachedWorktreeRoot(seg.Cwd)
				if root == "" {
					continue
				}
				count++
				if count > maxWorktreeObservations {
					return errors.New("too many worktree observations")
				}
				key := worktreeKey(root)
				remote := cmp.Or(seg.WorktreeRemote, seg.FallbackRepoURL)
				claim := claims[key]
				claim.observe(remote, seg.WorktreeRemote != "")
				claim.obsolete = claim.obsolete || !current
				if seg.FallbackRepoURL != "" && seg.FallbackRepoURL != remote {
					claim.observe(seg.FallbackRepoURL, false)
				}
				claims[key] = claim
				if !current || root != seg.Cwd {
					continue
				}
				origin, seen := out[key]
				if seg.UnverifiedRepo || seg.ExpectedOutsideGit || seg.RecordCount <= 0 || id == "" ||
					seen && origin.remote != remote || seg.FallbackRepoURL != "" && seg.FallbackRepoURL != remote {
					out[key] = worktreeOrigin{}
					continue
				}
				origin.remote = remote
				origin.witnesses = append(origin.witnesses, agents.WorktreeWitness{Source: source, ID: id, Linked: seg.WorktreeRemote != ""})
				out[key] = origin
			}
		}
		if err := closeRows(rows); err != nil {
			return err
		}
		return loadWorktreeClaims(ctx, tx, out, claims)
	})
	if err != nil {
		return nil
	}
	if len(claims) != 0 && opts.store != nil {
		if err := opts.store.write(true, func(ctx context.Context, tx *sql.Tx) error {
			for key, claim := range claims {
				if _, err := tx.ExecContext(ctx, `INSERT INTO meta(key, value) VALUES(?, ?) ON CONFLICT(key) DO NOTHING`, key, claim.owner); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			return nil
		}
	}
	return out
}

func cachedWorktreeRoot(cwd string) string {
	if !strings.Contains(cwd, "worktrees") {
		return ""
	}
	for dir := filepath.Clean(cwd); ; dir = filepath.Dir(dir) {
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		if filepath.Base(filepath.Dir(parent)) == "worktrees" {
			return dir
		}
	}
}

type worktreeClaim struct {
	owner    string
	linked   bool
	conflict bool
	obsolete bool
}

func (c *worktreeClaim) observe(remote string, linked bool) {
	owner := hashHex(remote)
	if c.owner != "" && c.owner != owner {
		c.conflict = true
		if linked == c.linked {
			c.owner = "ambiguous"
		}
	}
	if c.owner == "" || linked && !c.linked {
		c.owner, c.linked = owner, linked
	}
}

func loadWorktreeClaims(ctx context.Context, tx *sql.Tx, out map[string]worktreeOrigin, pending map[string]worktreeClaim) error {
	for key, claim := range pending {
		if _, ok := out[key]; !ok || claim.conflict {
			out[key] = worktreeOrigin{}
		}
		if claim.conflict && claim.obsolete {
			claim.owner = "ambiguous"
			pending[key] = claim
		}
	}
	rows, err := tx.QueryContext(ctx, `SELECT key, value FROM meta WHERE key GLOB 'worktree:*'`)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var key, owner string
		if err := rows.Scan(&key, &owner); err != nil {
			return err
		}
		delete(pending, key)
		if origin, ok := out[key]; !ok || hashHex(origin.remote) != owner {
			out[key] = worktreeOrigin{}
		}
		if len(out) > maxWorktreeObservations {
			return errors.New("too many worktree claims")
		}
	}
	return closeRows(rows)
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
