//go:build !windows

package opencode

import (
	"context"
	"database/sql"
	"time"
)

func loadAllMeta(ctx context.Context, tx *sql.Tx, schema dbSchema, table string) (map[string]sessionMeta, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id, `+metaColumns(schema, table)+` FROM `+table)
	if err != nil {
		return nil, err
	}
	out := map[string]sessionMeta{}
	for rows.Next() {
		var id string
		var m sessionMeta
		if err := rows.Scan(append([]any{&id}, m.scanDest()...)...); err != nil {
			_ = rows.Close()
			return nil, err
		}
		out[id] = m
	}
	return out, closeRows(rows)
}

func aggregateAll(ctx context.Context, tx *sql.Tx, aggs, from, where string) (map[string]tableAgg, error) {
	rows, err := tx.QueryContext(ctx, `SELECT session_id, `+aggs+` FROM `+from+` WHERE session_id IS NOT NULL`+where+` GROUP BY session_id`)
	if err != nil {
		return nil, err
	}
	out := map[string]tableAgg{}
	for rows.Next() {
		var id string
		var a tableAgg
		if err := rows.Scan(&id, &a.count, &a.maxUpdated, &a.maxKey); err != nil {
			_ = rows.Close()
			return nil, err
		}
		out[id] = a
	}
	return out, closeRows(rows)
}

func statAllSessionsTx(ctx context.Context, tx *sql.Tx, schema dbSchema, ids []string, now time.Time) (map[string]sessionStat, error) {
	var v1, v2 map[string]sessionMeta
	var msgs1, parts1, msgs2, moves2, parts2 map[string]tableAgg
	digests := map[string]string{}
	var err error
	if schema.v1() {
		if v1, err = loadAllMeta(ctx, tx, schema, "session"); err != nil {
			return nil, err
		}
		if msgs1, err = aggregateAll(ctx, tx, msgs1Agg, "message", ""); err != nil {
			return nil, err
		}
		if parts1, err = aggregateAll(ctx, tx, msgs1Agg, "part", ""); err != nil {
			return nil, err
		}
	}
	if schema.v2() {
		if v2, err = loadAllMeta(ctx, tx, schema, "session_v2"); err != nil {
			return nil, err
		}
		if msgs2, err = aggregateAll(ctx, tx, msgs2Agg(schema), "session_message", ""); err != nil {
			return nil, err
		}
		if moves2, err = aggregateAll(ctx, tx, moves2Agg(schema), "session_message", ` AND type = 'location-switched'`); err != nil {
			return nil, err
		}
		if err := digestMoves(ctx, tx, movesQuery(schema, ""), nil, func(sid, d string) { digests[sid] = d }); err != nil {
			return nil, err
		}
		if schema.has("session_part") {
			if parts2, err = aggregateAll(ctx, tx, parts2Agg, partsBySession(schema), ""); err != nil {
				return nil, err
			}
		}
	}
	out := make(map[string]sessionStat, len(ids))
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var in statInputs
		in.v1, in.in1 = v1[id]
		in.v2, in.in2 = v2[id]
		if in.in1 && in.in2 {
			if in.resumed, err = resumedUnder2(ctx, tx, schema, id, in.v1, in.v2); err != nil {
				return nil, err
			}
		}
		if statMode(in) == "" {
			continue
		}
		in.msgs1, in.parts1 = msgs1[id], parts1[id]
		in.msgs2, in.moves2, in.parts2 = seqAgg(msgs2, id), seqAgg(moves2, id), parts2[id]
		in.hasParts2 = schema.v2() && schema.has("session_part")
		in.movesDigest = digests[id]
		out[id] = buildStat(in, now)
	}
	return out, nil
}

func seqAgg(m map[string]tableAgg, id string) tableAgg {
	if a, ok := m[id]; ok {
		return a
	}
	return tableAgg{maxKey: "0"}
}
