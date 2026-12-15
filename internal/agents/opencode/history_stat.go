//go:build !windows

package opencode

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"time"
)

type sessionMeta struct {
	parent, directory, title, version        string
	created, updated, busy, idle, compacting int64
	suspended                                int64
	forkSession, forkBoundary                string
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

type statInputs struct {
	v1, v2        sessionMeta
	in1, in2      bool
	resumed       bool
	msgs1, parts1 tableAgg
	msgs2, moves2 tableAgg
	parts2        tableAgg
	hasParts2     bool
	movesDigest   string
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

func metaColumns(schema dbSchema, table string) string {
	return `COALESCE(parent_id,''), COALESCE(directory,''), COALESCE(title,''), COALESCE(version,''), time_created, time_updated, ` +
		optionalInt(schema, table, "time_busy") + `, ` + optionalInt(schema, table, "time_idle") + `, ` + optionalInt(schema, table, "time_compacting") + `, ` + optionalInt(schema, table, "time_suspended") + `, ` +
		optionalText(schema, table, "fork_session_id") + `, ` + optionalText(schema, table, "fork_boundary")
}

func (m *sessionMeta) scanDest() []any {
	return []any{&m.parent, &m.directory, &m.title, &m.version, &m.created, &m.updated, &m.busy, &m.idle, &m.compacting, &m.suspended, &m.forkSession, &m.forkBoundary}
}

func loadMeta(ctx context.Context, tx *sql.Tx, schema dbSchema, table, id string) (sessionMeta, bool, error) {
	var m sessionMeta
	err := tx.QueryRowContext(ctx, `SELECT `+metaColumns(schema, table)+` FROM `+table+` WHERE id = ?`, id).Scan(m.scanDest()...)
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
	if !schema.has("session_part") {
		return false, nil
	}
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM `+partsBySession(schema)+` WHERE session_id = ?)`, id).Scan(&n)
	return n > 0, err
}

func seqColumn(schema dbSchema) string {
	if schema.col("session_message", "seq") {
		return "seq"
	}
	return "time_created"
}

func partsBySession(schema dbSchema) string {
	if schema.col("session_part", "session_id") {
		return "session_part"
	}
	return `(SELECT m.session_id, p.message_id, p.ordinal, p.time_updated
		FROM session_part p JOIN session_message m ON m.id = p.message_id)`
}

const (
	msgs1Agg  = `COUNT(*), COALESCE(MAX(time_updated),0), COALESCE(MAX(id),'')`
	parts2Agg = `COUNT(*), COALESCE(MAX(time_updated),0), COALESCE(MAX(message_id || ':' || ordinal),'')`
)

func msgs2Agg(schema dbSchema) string {
	return `COUNT(*), COALESCE(MAX(time_updated),0), CAST(COALESCE(MAX(` + seqColumn(schema) + `),0) AS TEXT)`
}

func moves2Agg(schema dbSchema) string {
	return `COUNT(*), 0, CAST(COALESCE(MAX(` + seqColumn(schema) + `),0) AS TEXT)`
}

func movesQuery(schema dbSchema, where string) string {
	order := ` ORDER BY session_id, ` + seqColumn(schema) + `, id`
	return `SELECT session_id, COALESCE(` + seqColumn(schema) + `,0), COALESCE(id,''), CAST(COALESCE(data,'') AS BLOB) FROM session_message WHERE type = 'location-switched'` + where + order
}

func digestMoves(ctx context.Context, tx *sql.Tx, q string, args []any, into func(sessionID, digest string)) error {
	rows, err := tx.QueryContext(ctx, q, args...)
	if err != nil {
		return err
	}
	cur := ""
	h := sha256.New()
	started := false
	flush := func() {
		if started {
			into(cur, hex.EncodeToString(h.Sum(nil)))
		}
	}
	for rows.Next() {
		var sid, id string
		var seq int64
		var data []byte
		if err := rows.Scan(&sid, &seq, &id, &data); err != nil {
			_ = rows.Close()
			return err
		}
		if !started || sid != cur {
			flush()
			cur, started = sid, true
			h.Reset()
		}
		_, _ = fmt.Fprintf(h, "%d\x00%d:%s\x00%d:", seq, len(id), id, len(data))
		_, _ = h.Write(data)
	}
	if err := closeRows(rows); err != nil {
		return err
	}
	flush()
	return nil
}

func statSessionTx(ctx context.Context, tx *sql.Tx, schema dbSchema, id string, now time.Time) (sessionStat, error) {
	var in statInputs
	var err error
	if schema.v1() {
		if in.v1, in.in1, err = loadMeta(ctx, tx, schema, "session", id); err != nil {
			return sessionStat{}, err
		}
	}
	if schema.v2() {
		if in.v2, in.in2, err = loadMeta(ctx, tx, schema, "session_v2", id); err != nil {
			return sessionStat{}, err
		}
	}
	if in.in1 && in.in2 {
		if in.resumed, err = resumedUnder2(ctx, tx, schema, id, in.v1, in.v2); err != nil {
			return sessionStat{busy: in.v1.busyAt(now) || in.v2.busyAt(now)}, err
		}
	}
	mode := statMode(in)
	if mode == "" {
		return sessionStat{}, fs.ErrNotExist
	}
	if mode != "v2" {
		if in.msgs1, err = aggregate(ctx, tx, `SELECT `+msgs1Agg+` FROM message WHERE session_id = ?`, id); err != nil {
			return sessionStat{}, err
		}
		if in.parts1, err = aggregate(ctx, tx, `SELECT `+msgs1Agg+` FROM part WHERE session_id = ?`, id); err != nil {
			return sessionStat{}, err
		}
	}
	if mode != "v1" {
		if in.msgs2, err = aggregate(ctx, tx, `SELECT `+msgs2Agg(schema)+` FROM session_message WHERE session_id = ?`, id); err != nil {
			return sessionStat{}, err
		}
		if in.moves2, err = aggregate(ctx, tx, `SELECT `+moves2Agg(schema)+` FROM session_message WHERE session_id = ? AND type = 'location-switched'`, id); err != nil {
			return sessionStat{}, err
		}
		if err := digestMoves(ctx, tx, movesQuery(schema, ` AND session_id = ?`), []any{id}, func(_, d string) { in.movesDigest = d }); err != nil {
			return sessionStat{}, err
		}
		if in.hasParts2 = schema.has("session_part"); in.hasParts2 {
			if in.parts2, err = aggregate(ctx, tx, `SELECT `+parts2Agg+` FROM `+partsBySession(schema)+` WHERE session_id = ?`, id); err != nil {
				return sessionStat{}, err
			}
		}
	}
	return buildStat(in, now), nil
}

func statMode(in statInputs) string {
	switch {
	case in.in1 && in.in2:
		return map[bool]string{true: "v2+legacy", false: "v1"}[in.resumed]
	case in.in2:
		return "v2"
	case in.in1:
		return "v1"
	}
	return ""
}

func buildStat(in statInputs, now time.Time) sessionStat {
	st := sessionStat{busy: in.in1 && in.v1.busyAt(now) || in.in2 && in.v2.busyAt(now), mode: statMode(in)}
	var parts []string
	mod := int64(0)
	add := func(m sessionMeta, aggs ...tableAgg) {
		mod = max(mod, m.updated, m.created)
		parts = append(parts, m.parent, m.directory, m.title, m.version, fmt.Sprint(m.created, m.updated, m.busy, m.idle, m.compacting, m.suspended), m.forkSession, m.forkBoundary)
		for _, a := range aggs {
			mod = max(mod, a.maxUpdated)
			parts = append(parts, fmt.Sprint(a.count, a.maxUpdated), a.maxKey)
		}
	}
	if st.mode != "v2" {
		add(in.v1, in.msgs1, in.parts1)
		st.parentID = in.v1.parent
	}
	if st.mode != "v1" {
		aggs := []tableAgg{in.msgs2, in.moves2}
		if in.hasParts2 {
			aggs = append(aggs, in.parts2)
		}
		add(in.v2, aggs...)
		parts = append(parts, in.movesDigest)
		st.parentID = cmp.Or(in.v2.parent, st.parentID)
	}
	st.modTime = mod
	st.token = st.mode + "\x00" + strings.Join(parts, "\x00")
	return st
}
