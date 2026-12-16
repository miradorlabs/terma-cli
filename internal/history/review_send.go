package history

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"time"
)

type reviewSend struct {
	family *familyTransfer
	member *reviewMember
	key    string
	chunk  Chunk
	last   bool
	ack    reviewAck
	err    error
}

func (r *reviewSend) header(ctx context.Context, path string, personal bool) (string, error) {
	if r == nil || r.family == nil || r.family.lost {
		return "", nil
	}
	f := r.family
	if !personal || path != r.chunk.Path || path != otlpLogsPath && path != otlpTracesPath {
		r.err = f.retire()
		return "", r.err
	}
	if r.last {
		ok, err := r.member.seal(ctx)
		if err != nil {
			r.err = err
			return "", err
		}
		if !ok {
			r.err = f.retire()
			return "", r.err
		}
	}
	h, err := f.prepare(r.key, r.chunk, r.last)
	r.err = err
	return h, err
}

func (r *reviewSend) response(res postResult, doErr error) error {
	if r == nil || r.family == nil || r.family.lost {
		return nil
	}
	f := r.family
	if doErr != nil || res.captivePortal() || res.status >= 500 || res.status == http.StatusRequestTimeout {
		f.possible = f.possible || r.last
		return nil
	}
	if res.status/100 == 2 {
		r.ack = dataAck(res)
		if inspectSuccess(res.status, res.body) == nil {
			return nil
		}
		f.possible = f.possible || r.last && singleHeader(res.headers, reviewHeader) != "untracked"
	}
	if res.status == http.StatusUnauthorized || res.status == http.StatusTooManyRequests {
		return nil
	}
	r.err = f.retire()
	return r.err
}

func (l *routeLedger) ackReview(sp *routeSessionPlan, r *reviewSend, n int, hash string) error {
	if r == nil || r.family == nil || r.family.lost {
		return l.updateCheckpoint(sp, n, hash)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	rec, ok := l.st.InProgress[sp.key]
	if !ok {
		return errInventory
	}
	rec.AckedChunks, rec.AckedChainHash = n, hash
	err := l.store.write(true, func(ctx context.Context, tx *sql.Tx) error {
		if err := putSessionRecord(ctx, tx, "INSERT OR REPLACE", l.st.Enrollment, l.st.ProjectID, sessionStateInProgress, rec); err != nil {
			return err
		}
		if err := changeOne(ctx, tx, "UPDATE upload_v2_members SET acked=?,chain=? WHERE run=? AND rank=? AND member=? AND acked=? AND result=0", n, hash, r.family.run, r.family.rank, sp.key, n-1); err != nil {
			return err
		}
		return r.family.advance(ctx, tx, r.ack)
	})
	if err == nil {
		l.st.InProgress[sp.key] = rec
	}
	return err
}

func (l *routeLedger) reviewResult(sp *routeSessionPlan, d disposition, at time.Time) error {
	return l.store.write(true, func(ctx context.Context, tx *sql.Tx) error {
		eid := l.st.Enrollment
		var err error
		switch d {
		case failed:
			err = putFailedRecord(ctx, tx, "INSERT OR REPLACE", eid, l.st.ProjectID, l.st.Failed[sp.key])
		case untracked:
			err = putSessionRecord(ctx, tx, "INSERT OR REPLACE", eid, l.st.ProjectID, sessionStateDone, l.st.Done[sp.key])
		default:
			return errInventory
		}
		if err != nil {
			return err
		}
		if d == failed {
			if err := loseMember(ctx, tx, eid, sp.key); err != nil {
				return err
			}
		}
		return finishMember(ctx, tx, eid, sp.key, d, at)
	})
}

func loseMember(ctx context.Context, tx *sql.Tx, eid, key string) error {
	_, err := tx.ExecContext(ctx, `UPDATE upload_v2_slots SET lost=1,possible=possible OR terminal,terminal=0,pending_hash='',pending_key='',pending_path='' WHERE (run,rank)=(SELECT run,rank FROM upload_v2_members WHERE enrollment=? AND member=?) AND result=0`, eid, key)
	return err
}

func (q *sessionQueue) transmit(ctx context.Context, e *attemptEnv, cp checkpointState, ck *chunkCheckpointer, a *sessionAttempt, ch Chunk, last bool) error {
	skip, err := ck.observe(ch)
	if err != nil {
		a.callbackErr = err
		return err
	}
	if skip {
		a.emittedRecs += ch.Records
		a.emittedBytes += int64(len(ch.Body))
		return nil
	}
	if !a.markedInProgress {
		if err := e.beforeAttempt(ctx); err != nil {
			a.callbackErr = err
			return err
		}
		if err := q.l.markInProgress(e.sp, q.opts.Now(), e.preSnap.modTime, cp); err != nil {
			a.stateSaveErr = err
			return err
		}
		a.markedInProgress = true
	}
	var r *reviewSend
	if m := e.sp.review; m != nil && m.transfer != nil && !m.transfer.lost {
		r = &reviewSend{family: m.transfer, member: m, key: e.sp.key, chunk: ch, last: last && m.final}
	}
	if err := q.pacer.Send(ctx, SendRequest{
		Endpoint: q.endpoint, Path: ch.Path, ProjectID: q.l.b.project.ProjectID, Account: q.opts.Account, ServerKey: q.serverKey, Body: ch.Body, BeforeAttempt: e.beforeAttempt, FailOnSignInLost: q.opts.FailOnSignInLost, CheckSignInLost: q.opts.CheckSignInLost, review: r,
	}); err != nil {
		if r != nil && r.err != nil && !errors.Is(r.err, context.Canceled) {
			a.stateSaveErr = r.err
		}
		a.callbackErr, a.fromSend = err, true
		return err
	}
	n, hash := ck.acked()
	if err := q.l.ackReview(e.sp, r, n, hash); err != nil {
		a.stateSaveErr = err
		return err
	}
	a.emittedRecs += ch.Records
	a.emittedBytes += int64(len(ch.Body))
	return nil
}

type reviewMember struct {
	index, total            int
	enrollment              string
	routes                  []routeProof
	activity                int64
	loss                    bool
	digest, content, parent string
	resume                  bool
	transfer                *familyTransfer
	seal                    func(context.Context) (bool, error)
	final                   bool
	outcome                 string
}
