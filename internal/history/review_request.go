package history

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"math"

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

func (f *familyTransfer) advance(ctx context.Context, tx *sql.Tx, a reviewAck) error {
	if f.lost {
		return nil
	}
	f.witness = f.witness || a.witness
	f.possible = f.part.last && !a.tracked && (a.ambiguous || f.possible)
	f.lost = !a.tracked || f.part.last
	err := changeOne(ctx, tx, `UPDATE upload_v2_slots SET chunk=chunk+1,confirmed=?,prefix=pending_chain,pending_chain=NULL,witness=?,lost=?,possible=?,pending_key='',pending_path='',pending_hash='',terminal=0 WHERE run=? AND rank=? AND result=0 AND chunk=? AND pending_hash=?`, f.part.last && a.tracked, f.witness, f.lost, f.possible, f.run, f.rank, f.part.chunk, f.hash)
	if err != nil {
		return err
	}
	f.part.chain = [32]byte(f.pendingChain)
	f.hash = ""
	f.part.chunk++
	return nil
}
