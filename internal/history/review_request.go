package history

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"math"
	"time"

	"github.com/google/uuid"
)

type familyTransfer struct {
	slotID
	store                   *Store
	pendingChain            []byte
	part                    reviewPart
	lost, possible, witness bool
	key, path, hash         string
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

func (f *familyTransfer) retire() error {
	if f == nil || f.lost {
		return nil
	}
	err := f.store.write(true, func(ctx context.Context, tx *sql.Tx) error {
		return changeOne(ctx, tx, `UPDATE upload_v2_slots SET lost=1,possible=possible OR ?,terminal=0,pending_hash='',pending_path='',pending_key='' WHERE run=? AND rank=? AND result=0`, f.possible, f.run, f.rank)
	})
	if err == nil {
		f.lost = true
	}
	return err
}

func (f *familyTransfer) prepare(key string, ch Chunk, last bool) (string, error) {
	if f == nil || f.lost {
		return "", nil
	}
	sum := nextChainHash([32]byte{}, ch.Path, ch.Body)
	digest := hex.EncodeToString(sum[:])
	next := sha256.Sum256(append(f.part.chain[:], sum[:]...))
	part := f.part
	part.chain = next
	if f.hash != "" {
		if f.key != key || f.path != ch.Path || f.hash != digest || f.part.last != last || !bytes.Equal(f.pendingChain, next[:]) {
			return "", f.retire()
		}
		return part.header()
	}
	if !last && f.part.chunk == math.MaxUint32 {
		return "", f.retire()
	}
	f.part.last = last
	part.last = last
	header, err := part.header()
	if err != nil {
		return "", err
	}
	err = f.store.write(true, func(ctx context.Context, tx *sql.Tx) error {
		return changeOne(ctx, tx, `UPDATE upload_v2_slots SET pending_key=?,pending_path=?,pending_hash=?,pending_chain=?,terminal=? WHERE run=? AND rank=? AND chunk=? AND attempt=? AND result=0 AND lost=0 AND pending_hash=''`, key, ch.Path, digest, next[:], last, f.run, f.rank, f.part.chunk, f.part.attempt)
	})
	if err != nil {
		return "", err
	}
	f.pendingChain = next[:]
	f.key, f.path, f.hash = key, ch.Path, digest
	return header, nil
}

func (f *familyTransfer) advance(ctx context.Context, tx *sql.Tx, a reviewAck, now time.Time) error {
	if f.lost {
		return nil
	}
	f.witness = f.witness || a.witness
	if f.part.last && a.tracked {
		if !f.witness {
			return f.settle(ctx, tx, skipped, now)
		}
		return f.settle(ctx, tx, sent, now)
	}
	f.possible = f.part.last && !a.tracked && (a.ambiguous || f.possible)
	f.lost = !a.tracked || f.part.last
	err := changeOne(ctx, tx, `UPDATE upload_v2_slots SET chunk=chunk+1,prefix=pending_chain,pending_chain=NULL,witness=?,lost=?,possible=?,pending_key='',pending_path='',pending_hash='',terminal=0 WHERE run=? AND rank=? AND result=0 AND chunk=? AND pending_hash=?`, f.witness, f.lost, f.possible, f.run, f.rank, f.part.chunk, f.hash)
	if err != nil {
		return err
	}
	f.part.chain = [32]byte(f.pendingChain)
	f.hash = ""
	f.part.chunk++
	return nil
}

func (p *inventory) restart(ctx context.Context, q sessionQueue, f *familyTransfer, plans []*routeSessionPlan) (bool, error) {
	if f.possible || f.lost || f.part.attempt == math.MaxUint32 {
		return false, nil
	}
	l := q.l
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, sp := range plans {
		mod := l.st.resumeModTime(sp.key)
		if !mod.IsZero() && sp.file.ModTime.After(mod) {
			return false, nil
		}
	}
	eid := l.b.project.EnrollmentID
	var ok bool
	err := p.opts.store.write(true, func(_ context.Context, tx *sql.Tx) error {
		err := tx.QueryRowContext(ctx, `SELECT count(*)=? AND min(
   a.member IS NOT NULL AND m.result=0 AND r.authority=? AND s.lost=0 AND s.terminal=0 AND s.possible=0 AND
   a.source=s.source AND a.root=s.root AND a.parent=m.parent AND a.skip='' AND a.digest<>'' AND
   a.eligible=1 AND m.acked=coalesce(c.acked_chunks,0) AND m.chain=coalesce(c.acked_chain_hash,'')
  ) AND coalesce(max(a.witness),0) AND coalesce(max(a.digest<>m.fingerprint OR m.stamp<>?),0)
  FROM upload_v2_members m JOIN upload_v2_slots s USING(run,rank) JOIN upload_v2_runs r USING(run)
  LEFT JOIN upload_v2_stage a ON a.enrollment=m.enrollment AND a.member=m.member
  LEFT JOIN sessions c ON c.enrollment=m.enrollment AND c.session_key=m.member
  WHERE m.run=? AND m.rank=?`, len(plans), p.routes[eid].authority, p.opts.Version, f.run, f.rank).Scan(&ok)
		if err != nil || !ok {
			return err
		}
		if err := changeOne(ctx, tx, `UPDATE upload_v2_slots SET attempt=attempt+1,prefix=zeroblob(32),pending_chain=NULL,chunk=0,witness=0,pending_key='',pending_path='',pending_hash='' WHERE run=? AND rank=? AND result=0`, f.run, f.rank); err != nil {
			return err
		}
		for _, sp := range plans {
			if err := changeOne(ctx, tx, `UPDATE upload_v2_members SET fingerprint=?,stamp=?,acked=0,chain='' WHERE run=? AND rank=? AND member=?`, sp.review.digest, p.opts.Version, f.run, f.rank, sp.key); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE sessions SET acked_chunks=0,acked_chain_hash='',stamp_version=?,chunk_target_bytes=? WHERE enrollment=? AND session_key=? AND state='in_progress'`, p.opts.Version, TargetChunkBytes, eid, sp.key); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil || !ok {
		return false, err
	}
	for _, sp := range plans {
		if rec, ok := l.st.InProgress[sp.key]; ok {
			rec.AckedChunks, rec.AckedChainHash, rec.StampVersion, rec.ChunkTargetBytes = 0, "", p.opts.Version, TargetChunkBytes
			l.st.InProgress[sp.key] = rec
		}
	}
	f.part.chain = [32]byte{}
	f.part.attempt++
	f.part.chunk = 0
	f.hash, f.key, f.path, f.witness = "", "", "", false
	return true, nil
}
