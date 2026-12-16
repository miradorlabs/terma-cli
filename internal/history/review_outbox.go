//go:build historyupload_qa

package history

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"math"
	"net/http"
	"slices"
	"time"

	"github.com/google/uuid"
)

const controlDeadline = 5 * time.Second

type endNotice struct {
	run, project, enrollment, authority, source, generation string
	body                                                    []byte
	failures                                                int
	due                                                     int64
}

func (n endNotice) valid() bool {
	id, err := uuid.Parse(n.run)
	if err != nil || !validRun(id) || !reviewSource(n.source) || id.String() != n.run || len(n.body) != endLength+len(n.source) || n.body[0] != 2 || int(n.body[17]) != len(n.source) || string(n.body[18:18+len(n.source)]) != n.source || !bytes.Equal(n.body[1:17], id[:]) {
		return false
	}
	body := n.body[18+len(n.source):]
	var count uint64
	for i := 4; i < 24; i += 4 {
		count += uint64(binary.BigEndian.Uint32(body[i:]))
	}
	if count != uint64(binary.BigEndian.Uint32(body)) {
		return false
	}
	if binary.BigEndian.Uint32(body[4:]) == 0 {
		b, _ := newClose(id, n.source, 0, 0)
		return bytes.Equal(b.digest.Sum(nil), body[28:])
	}
	return true
}

func (s *Store) nextNotice(ctx context.Context) (endNotice, error) {
	var n endNotice
	err := s.read(func(_ context.Context, q queryer) error {
		return q.QueryRowContext(ctx, `SELECT run,project,enrollment,authority,source,generation,notice,failures,due FROM upload_v2_runs
   WHERE notice IS NOT NULL AND due<? ORDER BY due,run LIMIT 1`, int64(math.MaxInt64)).Scan(&n.run, &n.project, &n.enrollment, &n.authority, &n.source, &n.generation, &n.body, &n.failures, &n.due)
	})
	return n, err
}

func (o Options) endAllowed(ctx context.Context, n endNotice) bool {
	if ctx.Err() != nil || o.store.fenced.Load() || o.ReviewAllowed != nil && !o.ReviewAllowed() {
		return false
	}
	st, t, _, _, ok, err := recheckRouteProject(o, n.enrollment, o.Now())
	if err != nil || !ok || t.ProjectID != n.project || n.authority == "" || o.authority(st, t) != n.authority {
		return false
	}
	if o.ReviewGeneration == "" || n.generation != reviewHash(o.ReviewGeneration) {
		return false
	}
	sources := o.ReviewSources
	if sources == nil {
		sources = o.Sources
	}
	for _, src := range sources {
		if src.SourceSystem() == n.source {
			return sourceConsented(src, o, t.Policy.Global()) && ctx.Err() == nil
		}
	}
	return false
}

func (o Options) deliver(ctx context.Context, n endNotice) (bool, time.Duration) {
	if !o.endAllowed(ctx, n) {
		return false, time.Minute
	}
	t := o.Transport
	req := SendRequest{Endpoint: o.EndpointFor(n.project), Path: endPath, ProjectID: n.project, Account: o.Account, Body: n.body}
	token, named, err := t.credential(ctx, req)
	if err != nil || !named || token == "" {
		return false, time.Minute
	}
	client := t.HTTP
	if client == nil {
		client = NewHTTPClient()
		defer client.CloseIdleConnections()
	}
	safe := *client
	safe.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	if !o.endAllowed(ctx, n) {
		return false, time.Minute
	}
	res, err := t.postOnce(ctx, &safe, req, n.body, false, endPath, token, true)
	if err != nil {
		return false, 0
	}
	if endAck(res) {
		return true, 0
	}
	switch res.status {
	case http.StatusBadRequest, http.StatusUnsupportedMediaType:
		return false, -1
	case http.StatusNotFound, http.StatusMethodNotAllowed:
		return false, time.Hour
	case http.StatusUnauthorized:
		if t.SignIn != nil {
			t.SignIn.Refused(ctx, token)
		}
		return false, time.Minute
	case http.StatusForbidden:
		return false, time.Minute
	}
	return false, parseRetryAfter(res.retryAfter, o.Now(), time.Duration(math.MaxInt64))
}

func (o Options) attemptNotice(ctx context.Context, n endNotice) error {
	limit := controlDeadline
	if deadline, ok := ctx.Deadline(); ok {
		limit = min(limit, time.Until(deadline)*4/5)
	}
	attempt, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	valid := n.valid()
	ack, wait := false, time.Duration(-1)
	if valid {
		ack, wait = o.deliver(attempt, n)
	}
	if ctx.Err() != nil || o.ReviewAllowed != nil && !o.ReviewAllowed() {
		return context.Canceled
	}
	if ack && !o.endAllowed(ctx, n) {
		return context.Canceled
	}
	due := int64(math.MaxInt64)
	if wait >= 0 {
		delay := max(wait, time.Second<<min(n.failures, 10))
		now := o.Now().UnixNano()
		due = math.MaxInt64 - 1
		if now < math.MaxInt64-int64(delay) {
			due = now + int64(delay)
		}
	}
	return o.store.write(true, func(_ context.Context, tx *sql.Tx) error {
		if ctx.Err() != nil || o.ReviewAllowed != nil && !o.ReviewAllowed() {
			return context.Canceled
		}
		if ack {
			if err := changeOne(ctx, tx, "UPDATE upload_v2_runs SET acknowledged=1,notice=NULL WHERE run=? AND notice=?", n.run, n.body); err != nil {
				return err
			}
			_, err := tx.ExecContext(ctx, "DELETE FROM upload_v2_frontier WHERE run=?", n.run)
			return err
		}
		return changeOne(ctx, tx, "UPDATE upload_v2_runs SET failures=failures+1,due=? WHERE run=? AND notice=?", due, n.run, n.body)
	})
}

type noticePump struct {
	wake   chan struct{}
	finish chan struct{}
	done   chan error
}

func (p *noticePump) signal() {
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

func (p *noticePump) run(ctx context.Context, o Options) {
	var result error
	defer func() { p.done <- result }()
	budget := 30 * time.Second
	finishing := false
	for ctx.Err() == nil {
		if !o.Supervised && budget <= 0 {
			return
		}
		n, err := o.store.nextNotice(ctx)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			result = err
			return
		}
		delay := 30 * time.Second
		if err == nil {
			delay = fromNS(n.due).Sub(o.Now())
			if delay <= 0 {
				start := time.Now()
				attempt := ctx
				cancel := func() {}
				if !o.Supervised {
					attempt, cancel = context.WithTimeout(ctx, budget)
				}
				err = o.attemptNotice(attempt, n)
				cancel()
				budget -= time.Since(start)
				if err != nil {
					if !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
						result = err
					}
					return
				}
				continue
			}
		}
		if finishing && (err != nil || o.Supervised || delay >= budget) {
			return
		}
		start := time.Now()
		timer := time.NewTimer(min(delay, 30*time.Second))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-p.finish:
			finishing = true
			p.finish = nil
		case <-p.wake:
		case <-timer.C:
		}
		timer.Stop()
		if finishing && err == nil {
			budget -= min(delay, time.Since(start))
		}
	}
}

func (p *inventory) beginNotices(ctx context.Context) func(bool) error {
	worker, cancel := context.WithCancel(ctx)
	pump := &noticePump{wake: make(chan struct{}, 1), finish: make(chan struct{}), done: make(chan error, 1)}
	p.pump = pump
	finish := pump.finish
	go pump.run(worker, p.opts)
	return func(drain bool) error {
		defer cancel()
		if !drain {
			cancel()
		}
		close(finish)
		return <-pump.done
	}
}

func RetryHistoryEnd(ctx context.Context, o Options) error {
	if !ReviewBuild || !o.ReviewUploads || o.ServerKey || o.ReviewAllowed == nil || !o.ReviewAllowed() {
		return nil
	}
	path, err := DBPath(o.StateDir, o.Account, o.Profile)
	if err != nil || !dbExists(path) {
		return err
	}
	db, err := sql.Open("sqlite", storeDSN(path, "mode=rw&_pragma=busy_timeout(0)&_pragma=synchronous(FULL)&_txlock=immediate"))
	if err != nil {
		return err
	}
	db.SetMaxOpenConns(1)
	o.store = &Store{db: db, path: path, account: o.Account, profile: o.Profile}
	defer o.store.FenceAndClose()
	if err := checkMeta(ctx, db, o.Account, o.Profile); err != nil {
		return err
	}
	var found bool
	if err := db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='upload_v2_runs')").Scan(&found); err != nil || !found {
		return err
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	n, err := o.store.nextNotice(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil || n.due > o.Now().UnixNano() {
		return err
	}
	if o.ReloadState != nil {
		o.State, err = o.ReloadState()
		if err != nil {
			return err
		}
	}
	probe, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := probe.Rollback(); err != nil {
		return err
	}
	return o.attemptNotice(ctx, n)
}

func (o Options) pendingReview(ctx context.Context, issues []ProjectIssue) (bool, error) {
	var found bool
	err := o.store.read(func(_ context.Context, q queryer) error {
		rows, err := q.QueryContext(ctx, `SELECT DISTINCT r.enrollment FROM upload_v2_runs r WHERE closed=0 AND r.authority<>'' AND (r.request=?1 OR EXISTS(SELECT 1 FROM upload_v2_owners o WHERE o.run=r.run AND o.request=?1))`, o.ReviewRequest)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var eid string
			if err := rows.Scan(&eid); err != nil {
				return err
			}
			if !slices.ContainsFunc(issues, func(issue ProjectIssue) bool { return issue.EnrollmentID == eid && !issue.Retryable }) {
				found = true
				break
			}
		}
		return rows.Err()
	})
	return found, err
}

func endAck(r postResult) bool {
	return r.status == http.StatusNoContent && len(r.body) == 0 && singleHeader(r.headers, reviewHeader) == "2"
}
