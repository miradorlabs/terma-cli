//go:build !windows

package opencode

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/session"
)

const busyCeiling = 24 * time.Hour

func (Agent) SourceSystem() string { return name }

type sessionMeta struct {
	parent, directory, title, version        string
	created, updated, busy, idle, compacting int64
	suspended                                int64
}

type tableAgg struct {
	count, maxUpdated int64
	maxKey            string
}

type sessionStat struct {
	mode     string
	parentID string
	modTime  int64
	busy     bool
	token    string
}

func (m sessionMeta) busyAt(now time.Time) bool {
	recent := func(at int64) bool { return at > 0 && now.Sub(time.UnixMilli(at)) < busyCeiling }
	return m.busy > max(m.idle, m.suspended) && recent(m.busy) || recent(m.compacting)
}

func optionalInt(schema dbSchema, table, column string) string {
	if schema.col(table, column) {
		return "COALESCE(" + column + ",0)"
	}
	return "0"
}

func loadMeta(ctx context.Context, tx *sql.Tx, schema dbSchema, table, id string) (sessionMeta, bool, error) {
	var m sessionMeta
	q := `SELECT COALESCE(parent_id,''), COALESCE(directory,''), COALESCE(title,''), COALESCE(version,''), time_created, time_updated, ` +
		optionalInt(schema, table, "time_busy") + `, ` + optionalInt(schema, table, "time_idle") + `, ` + optionalInt(schema, table, "time_compacting") + `, ` + optionalInt(schema, table, "time_suspended") +
		` FROM ` + table + ` WHERE id = ?`
	err := tx.QueryRowContext(ctx, q, id).Scan(&m.parent, &m.directory, &m.title, &m.version, &m.created, &m.updated, &m.busy, &m.idle, &m.compacting, &m.suspended)
	if errors.Is(err, sql.ErrNoRows) {
		return m, false, nil
	}
	return m, err == nil, err
}

func aggregate(ctx context.Context, tx *sql.Tx, q, id string) (tableAgg, error) {
	var a tableAgg
	err := tx.QueryRowContext(ctx, q, id).Scan(&a.count, &a.maxUpdated, &a.maxKey)
	return a, err
}

func resumedUnder2(ctx context.Context, tx *sql.Tx, schema dbSchema, id string, v1, v2 sessionMeta) (bool, error) {
	if v2.updated > v1.updated {
		return true, nil
	}
	var n int
	err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM (SELECT 1 FROM session_message sm WHERE sm.session_id = ? AND NOT EXISTS (SELECT 1 FROM message m WHERE m.id = sm.id) AND sm.time_created > (SELECT COALESCE(MAX(time_created), 0) FROM message WHERE session_id = ?) LIMIT 1)`, id, id).Scan(&n)
	if err != nil || n > 0 {
		return n > 0, err
	}
	if !schema.has("session_part") || !schema.col("session_part", "session_id") {
		return false, nil
	}
	err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM (SELECT 1 FROM session_part WHERE session_id = ? LIMIT 1)`, id).Scan(&n)
	return n > 0, err
}

func statSessionTx(ctx context.Context, tx *sql.Tx, schema dbSchema, id string, now time.Time) (sessionStat, error) {
	var v1, v2 sessionMeta
	var in1, in2 bool
	var err error
	if schema.v1() {
		if v1, in1, err = loadMeta(ctx, tx, schema, "session", id); err != nil {
			return sessionStat{}, err
		}
	}
	if schema.v2() {
		if v2, in2, err = loadMeta(ctx, tx, schema, "session_v2", id); err != nil {
			return sessionStat{}, err
		}
	}
	st := sessionStat{busy: in1 && v1.busyAt(now) || in2 && v2.busyAt(now)}
	switch {
	case in1 && in2:
		resumed, err := resumedUnder2(ctx, tx, schema, id, v1, v2)
		if err != nil {
			return st, err
		}
		st.mode = map[bool]string{true: "v2+legacy", false: "v1"}[resumed]
	case in2:
		st.mode = "v2"
	case in1:
		st.mode = "v1"
	default:
		return st, fs.ErrNotExist
	}
	var parts []string
	mod := int64(0)
	add := func(m sessionMeta, aggs ...tableAgg) {
		mod = max(mod, m.updated, m.created)
		parts = append(parts, m.parent, m.directory, m.title, m.version, fmt.Sprint(m.created, m.updated, m.busy, m.idle, m.compacting, m.suspended))
		for _, a := range aggs {
			mod = max(mod, a.maxUpdated)
			parts = append(parts, fmt.Sprint(a.count, a.maxUpdated), a.maxKey)
		}
	}
	if st.mode != "v2" {
		msgs, err := aggregate(ctx, tx, `SELECT COUNT(*), COALESCE(MAX(time_updated),0), COALESCE(MAX(id),'') FROM message WHERE session_id = ?`, id)
		if err != nil {
			return st, err
		}
		prts, err := aggregate(ctx, tx, `SELECT COUNT(*), COALESCE(MAX(time_updated),0), COALESCE(MAX(id),'') FROM part WHERE session_id = ?`, id)
		if err != nil {
			return st, err
		}
		add(v1, msgs, prts)
		st.parentID = v1.parent
	}
	if st.mode != "v1" {
		seq := "0"
		if schema.col("session_message", "seq") {
			seq = "seq"
		}
		msgs, err := aggregate(ctx, tx, `SELECT COUNT(*), COALESCE(MAX(time_updated),0), CAST(COALESCE(MAX(`+seq+`),0) AS TEXT) FROM session_message WHERE session_id = ?`, id)
		if err != nil {
			return st, err
		}
		moves, err := aggregate(ctx, tx, `SELECT COUNT(*), 0, CAST(COALESCE(MAX(`+seq+`),0) AS TEXT) FROM session_message WHERE session_id = ? AND type = 'location-switched'`, id)
		if err != nil {
			return st, err
		}
		aggs := []tableAgg{msgs, moves}
		if schema.has("session_part") && schema.col("session_part", "session_id") {
			prts, err := aggregate(ctx, tx, `SELECT COUNT(*), COALESCE(MAX(time_updated),0), COALESCE(MAX(message_id || ':' || ordinal),'') FROM session_part WHERE session_id = ?`, id)
			if err != nil {
				return st, err
			}
			aggs = append(aggs, prts)
		}
		add(v2, aggs...)
		st.parentID = cmp.Or(v2.parent, st.parentID)
	}
	st.modTime = mod
	st.token = st.mode + "\x00" + strings.Join(parts, "\x00")
	return st, nil
}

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
			for _, id := range ids {
				st, err := statSessionTx(ctx, tx, schema, id, now)
				if err != nil {
					return err
				}
				f := agents.HistoryFile{SourceSystem: name, SessionID: id, Path: path, ModTime: time.UnixMilli(st.modTime)}
				if st.parentID != id && session.ValidID(st.parentID) {
					f.ParentSessionID = st.parentID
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
