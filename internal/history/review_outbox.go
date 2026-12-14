package history

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"time"

	"github.com/google/uuid"
)

const controlDeadline = 5 * time.Second

type endNotice struct {
	run, project, enrollment, authority, sources string
	body                                         []byte
	failures                                     int
	due                                          int64
}

func (n endNotice) valid() bool {
	id, err := uuid.Parse(n.run)
	if err != nil || !validRun(id) || len(n.body) != endLength || n.body[0] != 1 || !bytes.Equal(n.body[1:17], id[:]) {
		return false
	}
	var count uint64
	for i := 21; i < 41; i += 4 {
		count += uint64(binary.BigEndian.Uint32(n.body[i:]))
	}
	if count != uint64(binary.BigEndian.Uint32(n.body[17:])) {
		return false
	}
	if binary.BigEndian.Uint32(n.body[21:]) == 0 {
		b, _ := newClose(id, 0, 0)
		return bytes.Equal(b.digest.Sum(nil), n.body[45:])
	}
	return true
}

func (s *Store) nextNotice(ctx context.Context) (endNotice, error) {
	var n endNotice
	err := s.read(func(_ context.Context, q queryer) error {
		return q.QueryRowContext(ctx, `SELECT run,project,enrollment,authority,sources,notice,failures,due FROM review_runs
   WHERE notice IS NOT NULL AND due<? ORDER BY due,run LIMIT 1`, int64(math.MaxInt64)).Scan(&n.run, &n.project, &n.enrollment, &n.authority, &n.sources, &n.body, &n.failures, &n.due)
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
	var consent reviewConsent
	if json.Unmarshal([]byte(n.sources), &consent) != nil || len(consent.Required) == 0 || st.ConsentGeneration < consent.Generation {
		return false
	}
	sources := o.ReviewSources
	if sources == nil {
		sources = o.Sources
	}
	for _, name := range consent.Required {
		allowed := false
		for _, src := range sources {
			if name == src.SourceSystem() && sourceConsented(src, o, t.Policy.Global()) {
				allowed = true
				break
			}
		}
		if !allowed {
			return false
		}
	}
	return ctx.Err() == nil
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
		if now < math.MaxInt64-int64(delay) {
			due = now + int64(delay)
		}
	}
	return o.store.write(true, func(_ context.Context, tx *sql.Tx) error {
		if ctx.Err() != nil || o.ReviewAllowed != nil && !o.ReviewAllowed() {
			return context.Canceled
		}
		if ack {
			return changeOne(ctx, tx, "UPDATE review_runs SET acknowledged=1,notice=NULL WHERE run=? AND notice=?", n.run, n.body)
		}
		return changeOne(ctx, tx, "UPDATE review_runs SET failures=failures+1,due=? WHERE run=? AND notice=?", due, n.run, n.body)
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

func (o *Options) beginNotices(ctx context.Context) func(bool) error {
	worker, cancel := context.WithCancel(ctx)
	pump := &noticePump{wake: make(chan struct{}, 1), finish: make(chan struct{}), done: make(chan error, 1)}
	o.pump = pump
	finish := pump.finish
	go pump.run(worker, *o)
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
	if !o.ReviewUploads || o.ServerKey || o.ReviewAllowed == nil || !o.ReviewAllowed() {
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
	if err := db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='review_runs')").Scan(&found); err != nil || !found {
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

func (o Options) pendingReview(ctx context.Context) (bool, error) {
	var found bool
	err := o.store.read(func(_ context.Context, q queryer) error {
		return q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM review_runs r WHERE closed=0 AND (r.request=?1 OR EXISTS(SELECT 1 FROM review_owners o WHERE o.run=r.run AND o.request=?1)))`, o.ReviewRequest).Scan(&found)
	})
	return found, err
}
