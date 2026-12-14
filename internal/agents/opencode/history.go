//go:build !windows

package opencode

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"slices"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/session"
)

const busyCeiling = 24 * time.Hour

func (Agent) SourceSystem() string { return name }

func listSessionIDs(ctx context.Context, tx *sql.Tx, schema dbSchema) ([]string, error) {
	var ids []string
	for _, table := range []string{"session_v2", "session"} {
		if table == "session_v2" && !schema.v2() || table == "session" && !schema.v1() {
			continue
		}
		rows, err := tx.QueryContext(ctx, `SELECT id FROM `+table)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				_ = rows.Close()
				return nil, err
			}
			if session.ValidID(id) {
				ids = append(ids, id)
			}
		}
		if err := closeRows(rows); err != nil {
			return nil, err
		}
	}
	slices.Sort(ids)
	return slices.Compact(ids), nil
}

func (Agent) DiscoverHistory(ctx context.Context, opts agents.HistoryDiscoverOptions) ([]agents.HistoryFile, error) {
	now := cmp.Or(opts.Now, time.Now())
	paths, unreadable := opencodeDBPaths()
	found := map[string]agents.HistoryFile{}
	var out []agents.HistoryFile
	if unreadable != "" {
		out = append(out, sentinelFile(unreadable))
	}
	for _, path := range paths {
		var files []agents.HistoryFile
		err := withOpenCodeDB(ctx, path, func(tx *sql.Tx) error {
			files = nil
			schema, err := detectSchema(ctx, tx)
			if err != nil {
				return err
			}
			ids, err := listSessionIDs(ctx, tx, schema)
			if err != nil {
				return err
			}
			stats, err := statAllSessionsTx(ctx, tx, schema, ids, now)
			if err != nil {
				return err
			}
			for _, id := range ids {
				st, ok := stats[id]
				if !ok {
					return fs.ErrNotExist
				}
				f := agents.HistoryFile{SourceSystem: name, SessionID: id, Path: path, ModTime: time.UnixMilli(st.modTime), CacheToken: st.token}
				if st.parentID != id && session.ValidID(st.parentID) {
					f.ParentSessionID = st.parentID
					f.RequireParentRoute = true
				}
				f.Active = opts.ActiveWindow > 0 && (now.Sub(f.ModTime) < opts.ActiveWindow || st.busy)
				f.OutsideSince = !opts.Since.IsZero() && f.ModTime.Before(opts.Since)
				files = append(files, f)
			}
			return nil
		})
		if errors.Is(err, context.Canceled) || ctx.Err() != nil {
			return nil, cmp.Or(ctx.Err(), err)
		}
		if err != nil {
			out = append(out, sentinelFile(path))
			continue
		}
		for _, f := range files {
			prev, ok := found[f.SessionID]
			if !ok || f.ModTime.After(prev.ModTime) || f.ModTime.Equal(prev.ModTime) && f.Path < prev.Path {
				found[f.SessionID] = f
			}
		}
	}
	for _, f := range found {
		out = append(out, f)
	}
	slices.SortFunc(out, func(a, b agents.HistoryFile) int {
		return cmp.Or(a.ModTime.Compare(b.ModTime), strings.Compare(a.SessionID, b.SessionID), strings.Compare(a.Path, b.Path))
	})
	return out, nil
}

func sentinelFile(path string) agents.HistoryFile {
	return agents.HistoryFile{SourceSystem: name, SessionID: dbSentinelID(path), Path: path, CompanionReadError: path}
}

func (Agent) StatHistorySession(ctx context.Context, file agents.HistoryFile, companions []agents.HistoryFile) (agents.HistorySessionSnapshot, error) {
	now := time.Now()
	byDB := map[string][]string{}
	for _, f := range append([]agents.HistoryFile{file}, companions...) {
		if f.CompanionReadError != "" {
			return agents.HistorySessionSnapshot{}, fs.ErrPermission
		}
		if !slices.Contains(byDB[f.Path], f.SessionID) {
			byDB[f.Path] = append(byDB[f.Path], f.SessionID)
		}
	}
	dbs := make([]string, 0, len(byDB))
	for p := range byDB {
		dbs = append(dbs, p)
	}
	slices.Sort(dbs)
	var snap agents.HistorySessionSnapshot
	var tokens []string
	for _, path := range dbs {
		ids := byDB[path]
		slices.Sort(ids)
		var stats []sessionStat
		err := withOpenCodeDB(ctx, path, func(tx *sql.Tx) error {
			stats = nil
			schema, err := detectSchema(ctx, tx)
			if err != nil {
				return err
			}
			for _, id := range ids {
				st, err := statSessionTx(ctx, tx, schema, id, now)
				if err != nil {
					return err
				}
				stats = append(stats, st)
			}
			return nil
		})
		if err != nil {
			if cerr := ctx.Err(); cerr != nil {
				return agents.HistorySessionSnapshot{}, cerr
			}
			return agents.HistorySessionSnapshot{}, err
		}
		for i, st := range stats {
			if t := time.UnixMilli(st.modTime); t.After(snap.ModTime) {
				snap.ModTime = t
			}
			snap.Busy = snap.Busy || st.busy
			tokens = append(tokens, path+"\x00"+ids[i]+"\x00"+st.token)
		}
	}
	snap.Token = strings.Join(tokens, "\x01")
	return snap, nil
}

func readNormalizedSession(ctx context.Context, tx *sql.Tx, id string, scanOnly bool) (*ocSession, error) {
	schema, err := detectSchema(ctx, tx)
	if err != nil {
		return nil, err
	}
	st, err := statSessionTx(ctx, tx, schema, id, time.Now())
	if err != nil {
		return nil, err
	}
	switch st.mode {
	case "v1":
		return readV1SessionTx(ctx, tx, id, nil, scanOnly)
	case "v2":
		return readV2SessionTx(ctx, tx, schema, id, nil, scanOnly)
	}
	known, newest := map[string]bool{}, int64(0)
	if err := eachRow(ctx, tx, `SELECT id, time_created FROM message WHERE session_id = ?`, id, func(rowID string, created int64) {
		known[rowID], newest = true, max(newest, created)
	}); err != nil {
		return nil, err
	}
	survivors := map[string]bool{}
	if err := eachRow(ctx, tx, `SELECT id, time_created FROM session_message WHERE session_id = ?`, id, func(rowID string, _ int64) {
		survivors[rowID] = known[rowID]
	}); err != nil {
		return nil, err
	}
	legacy, err := readV1SessionTx(ctx, tx, id, survivors, scanOnly)
	if err != nil {
		return nil, err
	}
	resumed, err := readV2SessionTx(ctx, tx, schema, id, func(m msgRow) bool { return known[m.id] || m.created <= newest }, scanOnly)
	if err != nil {
		return nil, err
	}
	cwds := map[string]bool{}
	resumed.events = append(legacy.events, resumed.events...)
	for _, ev := range resumed.events {
		cwds[ev.cwd] = true
	}
	resolved := map[string]bool{}
	for cwd := range cwds {
		resolved[evalSymlinksIfExists(cwd)] = true
	}
	resumed.suppressTitle = resumed.suppressTitle || legacy.suppressTitle || len(resolved) > 1
	return resumed, nil
}

func eachRow(ctx context.Context, tx *sql.Tx, q, id string, fn func(string, int64)) error {
	rows, err := tx.QueryContext(ctx, q, id)
	if err != nil {
		return err
	}
	for rows.Next() {
		var rowID string
		var created int64
		if err := rows.Scan(&rowID, &created); err != nil {
			_ = rows.Close()
			return err
		}
		fn(rowID, created)
	}
	return closeRows(rows)
}

func (Agent) RecheckHistoryFamily(ctx context.Context, f agents.HistoryFile, companions []agents.HistoryFile) bool {
	paths, bad := opencodeDBPaths()
	if bad != "" || len(paths) != 1 || paths[0] != f.Path {
		return false
	}
	parents := map[string]string{f.SessionID: f.ParentSessionID}
	for _, c := range companions {
		if c.Path != f.Path {
			return false
		}
		parents[c.SessionID] = c.ParentSessionID
	}
	return withOpenCodeDB(ctx, f.Path, func(tx *sql.Tx) error {
		schema, err := detectSchema(ctx, tx)
		if err != nil {
			return err
		}
		seen := map[string]bool{}
		for _, table := range []string{"session", "session_v2"} {
			if table == "session" && !schema.v1() || table == "session_v2" && !schema.v2() {
				continue
			}
			for id := range parents {
				rows, err := tx.QueryContext(ctx, "SELECT id,coalesce(parent_id,'') FROM "+table+" WHERE parent_id=? OR id=?", id, id)
				if err != nil {
					return err
				}
				for rows.Next() {
					var member, parent string
					if err := rows.Scan(&member, &parent); err != nil {
						_ = rows.Close()
						return err
					}
					if expected, ok := parents[member]; !ok || expected != parent {
						_ = rows.Close()
						return fs.ErrInvalid
					}
					seen[member] = true
				}
				if err := closeRows(rows); err != nil {
					return err
				}
			}
		}
		if len(seen) != len(parents) {
			return fs.ErrInvalid
		}
		return nil
	}) == nil
}
