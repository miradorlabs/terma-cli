//go:build historyupload_qa

package history

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"errors"
	"unicode/utf8"

	"github.com/google/uuid"
)

const reviewSchema = `
CREATE TABLE IF NOT EXISTS upload_v2_frontier(run TEXT NOT NULL,member TEXT NOT NULL,root TEXT NOT NULL,digest TEXT NOT NULL,assigned INTEGER NOT NULL DEFAULT 0,excluded INTEGER NOT NULL DEFAULT 0,PRIMARY KEY(run,member));
CREATE TABLE IF NOT EXISTS upload_v2_runs (
 run TEXT PRIMARY KEY, request TEXT NOT NULL, intent TEXT NOT NULL,
 enrollment TEXT NOT NULL, project TEXT NOT NULL, authority TEXT NOT NULL,
 source TEXT NOT NULL,generation TEXT NOT NULL, staged INTEGER NOT NULL DEFAULT 0, exhausted INTEGER NOT NULL DEFAULT 0, fixed INTEGER NOT NULL DEFAULT 0, cutoff TEXT NOT NULL, sequence INTEGER NOT NULL,
 total INTEGER NOT NULL, excluded INTEGER NOT NULL, remaining INTEGER NOT NULL,
 deferred TEXT NOT NULL DEFAULT '', passes INTEGER NOT NULL DEFAULT 0,
 closed INTEGER NOT NULL DEFAULT 0, acknowledged INTEGER NOT NULL DEFAULT 0,
 notice BLOB, due INTEGER NOT NULL DEFAULT 0, failures INTEGER NOT NULL DEFAULT 0,
 UNIQUE(request,enrollment,source)
);
CREATE INDEX IF NOT EXISTS upload_v2_open ON upload_v2_runs(intent,closed,enrollment);
CREATE INDEX IF NOT EXISTS upload_v2_due ON upload_v2_runs(due,run) WHERE notice IS NOT NULL;
CREATE TABLE IF NOT EXISTS upload_v2_owners (
 request TEXT NOT NULL, run TEXT NOT NULL, PRIMARY KEY(request,run)
);
CREATE TABLE IF NOT EXISTS upload_v2_slots (
 run TEXT NOT NULL, rank INTEGER NOT NULL, source TEXT NOT NULL, root TEXT NOT NULL,
 attempt INTEGER NOT NULL DEFAULT 1, chunk INTEGER NOT NULL DEFAULT 0,
 witness INTEGER NOT NULL DEFAULT 0, lost INTEGER NOT NULL DEFAULT 0,
 confirmed INTEGER NOT NULL DEFAULT 0, reason TEXT NOT NULL DEFAULT '', possible INTEGER NOT NULL DEFAULT 0, result INTEGER NOT NULL DEFAULT 0,
 prefix BLOB NOT NULL DEFAULT (zeroblob(32)), pending_chain BLOB, pending_key TEXT NOT NULL DEFAULT '', pending_path TEXT NOT NULL DEFAULT '',
 pending_hash TEXT NOT NULL DEFAULT '', terminal INTEGER NOT NULL DEFAULT 0,
 PRIMARY KEY(run,rank), UNIQUE(run,source,root)
);
CREATE TABLE IF NOT EXISTS upload_v2_members (
 run TEXT NOT NULL, rank INTEGER NOT NULL, ordinal INTEGER NOT NULL,
 enrollment TEXT NOT NULL, member TEXT NOT NULL, fingerprint TEXT NOT NULL,
 parent TEXT NOT NULL, stamp TEXT NOT NULL, target INTEGER NOT NULL,
 acked INTEGER NOT NULL DEFAULT 0,chain TEXT NOT NULL DEFAULT '',
 result INTEGER NOT NULL DEFAULT 0, PRIMARY KEY(run,rank,ordinal),
 UNIQUE(enrollment,member)
);
`

func (s *Store) initReview() error {
	return s.write(true, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, reviewSchema)
		return err
	})
}

func (s *Store) transfer(ctx context.Context, enrollment, key string) (*familyTransfer, error) {
	f := &familyTransfer{store: s}
	var source, root string
	var prefix, next []byte
	err := s.read(func(_ context.Context, q queryer) error {
		return q.QueryRowContext(ctx, `SELECT s.run,s.rank,CASE WHEN r.fixed THEN r.total ELSE 0 END,s.source,s.root,s.attempt,s.chunk,s.witness,s.lost,s.possible,s.pending_key,s.pending_path,s.pending_hash,s.terminal,s.prefix,s.pending_chain
    FROM upload_v2_members m JOIN upload_v2_slots s USING(run,rank) JOIN upload_v2_runs r USING(run)
    WHERE m.enrollment=? AND m.member=? AND m.result=0 AND s.result=0 AND r.closed=0`, enrollment, key).Scan(&f.run, &f.rank, &f.part.total, &source, &root, &f.part.attempt, &f.part.chunk, &f.witness, &f.lost, &f.possible, &f.key, &f.path, &f.hash, &f.part.last, &prefix, &next)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if f.lost {
		return f, nil
	}
	if len(prefix) != 32 || f.hash != "" && len(next) != 32 {
		return nil, errInventory
	}
	f.part.chain = [32]byte(prefix)
	f.part.source = source
	if f.hash != "" {
		f.pendingChain = next
	}
	f.part.index = f.rank
	f.part.run, err = uuid.Parse(f.run)
	if err != nil {
		return nil, errInventory
	}
	f.part.home, err = reviewHome(f.part.run, source, root)
	if err != nil {
		return nil, err
	}
	if f.part.last {
		f.possible = true
	}
	return f, nil
}

func reviewHome(run uuid.UUID, source, root string) ([32]byte, error) {
	h := sha256.New()
	h.Write(run[:])
	for _, s := range []string{source, root} {
		if s == "" || len(s) > 512 || !utf8.ValidString(s) {
			return [32]byte{}, errInventory
		}
		h.Write(binary.BigEndian.AppendUint32(nil, uint32(len(s))))
		h.Write([]byte(s))
	}
	var out [32]byte
	h.Sum(out[:0])
	return out, nil
}

func parkObsolete(ctx context.Context, tx *sql.Tx, eid, source, authority string) error {
	const obsolete = `SELECT run FROM upload_v2_runs WHERE enrollment=? AND source=? AND closed=0 AND authority<>? AND authority<>''`
	if _, err := tx.ExecContext(ctx, `UPDATE upload_v2_slots SET reason='authority_changed',lost=1 WHERE result=0 AND run IN (`+obsolete+")", eid, source, authority); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM upload_v2_members WHERE run IN ("+obsolete+")", eid, source, authority); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, "UPDATE upload_v2_runs SET authority='',intent='' WHERE run IN ("+obsolete+")", eid, source, authority)
	return err
}

func refreshGeneration(ctx context.Context, tx *sql.Tx, run, eid, generation string) error {
	_, err := tx.ExecContext(ctx, `UPDATE upload_v2_runs SET generation=?1 WHERE run=?2 AND generation<>?1 AND closed=0
 AND NOT EXISTS(SELECT 1 FROM upload_v2_slots WHERE run=?2 AND (possible=1 OR terminal=1 OR confirmed=1))
 AND NOT EXISTS(SELECT 1 FROM upload_v2_frontier f LEFT JOIN upload_v2_stage a
 ON a.member=f.member AND a.enrollment=?3 AND a.root=f.root WHERE f.run=?2 AND
 (a.member IS NULL OR (a.digest<>f.digest AND NOT (a.eligible AND f.assigned AND EXISTS(
 SELECT 1 FROM upload_v2_members m JOIN upload_v2_slots s USING(run,rank) WHERE m.run=?2 AND m.member=f.member AND m.result=0 AND s.lost=0)))))`, generation, run, eid)
	return err
}
