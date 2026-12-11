package history

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/miradorlabs/terma-cli/internal/routing"
)

const (
	UploadWorkers         = 4
	concurrentQueueMin    = 8
	DoneSaveBatch         = 1
	maxInProgressFailures = 3
	strikeCooldown        = 6 * time.Hour
)

var errWorkerStopped = errors.New("another upload worker stopped this project")

type routeStop struct {
	skipReason string
	reason     string
	settled    bool
	terminal   bool
}

type routeLedger struct {
	mu         sync.Mutex
	stateDir   string
	store      *Store
	supervised bool
	st         *RouteState
	b          *routeBucket
	sum        *Summary
	report     func(ProgressEvent)
	orgBlocked map[string]string
}

func newRouteLedger(opts Options, st *RouteState, b *routeBucket, report func(ProgressEvent), orgBlocked map[string]string, sum *Summary) *routeLedger {
	return &routeLedger{stateDir: opts.StateDir, store: opts.store, supervised: opts.Supervised, st: st, b: b, sum: sum, report: report, orgBlocked: orgBlocked}
}

func (l *routeLedger) persist(fn func(s *Store, enrollment, projectID string) error) error {
	var err error
	if l.store == nil {
		err = SaveState(l.stateDir, *l.st)
	} else {
		err = fn(l.store, l.st.Enrollment, l.st.ProjectID)
	}
	if err != nil {
		return fmt.Errorf("save history state: %w", err)
	}
	return nil
}

func (l *routeLedger) persistInProgress(key string, durable bool) error {
	return l.persist(func(s *Store, enrollment, projectID string) error {
		return s.PutInProgress(enrollment, projectID, l.st.InProgress[key], durable)
	})
}

func (l *routeLedger) flush() error { return nil }

func (l *routeLedger) droppedRecords(n int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.sum.addSkippedSegment(SkipRecordTooLarge, n)
}

func (l *routeLedger) skip(sp *routeSessionPlan, reason string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.sum.addSkippedSession(reason, 1)
	if reason == SkipActive || reason == SkipUnreadable {
		l.sum.addDeferred(reason, sp.file.SourceSystem, sp.file.SessionID)
	}
	l.report(sessionEvent(ProgressSessionSkipped, l.b, sp, reason))
}

func (l *routeLedger) start(sp *routeSessionPlan, idx, total int, modTime time.Time) (time.Time, checkpointState) {
	l.mu.Lock()
	defer l.mu.Unlock()
	start := sessionEvent(ProgressSessionStart, l.b, sp, "")
	start.Index, start.Total = idx, total
	l.report(start)
	var cp checkpointState
	if rec, ok := l.st.InProgress[sp.key]; ok {
		cp = checkpointState{acked: rec.AckedChunks, hash: rec.AckedChainHash, target: rec.ChunkTargetBytes, stamp: rec.StampVersion}
	}
	if prev := l.st.resumeModTime(sp.key); !prev.IsZero() && modTime.After(prev) {
		return prev, cp
	}
	return time.Time{}, cp
}

func (l *routeLedger) markInProgress(sp *routeSessionPlan, at, modTime time.Time, cp checkpointState) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.st.MarkInProgress(sp.file.SourceSystem, sp.file.SessionID, at, sp.records, sp.estimatedBytes, modTime)
	rec := l.st.InProgress[sp.key]
	if rec.ChunkTargetBytes <= 0 {
		rec.ChunkTargetBytes, rec.StampVersion = cp.target, cp.stamp
		rec.AckedChunks, rec.AckedChainHash = 0, ""
	}
	l.st.InProgress[sp.key] = rec
	return l.persistInProgress(sp.key, true)
}

func (l *routeLedger) updateCheckpoint(sp *routeSessionPlan, acked int, hash string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	rec, ok := l.st.InProgress[sp.key]
	if !ok {
		return nil
	}
	rec.AckedChunks, rec.AckedChainHash = acked, hash
	l.st.InProgress[sp.key] = rec
	return l.persist(func(s *Store, enrollment, _ string) error {
		return s.UpdateCheckpoint(enrollment, sp.key, acked, hash)
	})
}

func (l *routeLedger) resetCheckpoint(sp *routeSessionPlan, cp checkpointState) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	rec, ok := l.st.InProgress[sp.key]
	if !ok {
		return nil
	}
	rec.AckedChunks, rec.AckedChainHash = 0, ""
	rec.ChunkTargetBytes, rec.StampVersion = cp.target, cp.stamp
	l.st.InProgress[sp.key] = rec
	return l.persistInProgress(sp.key, false)
}

func (l *routeLedger) parentPresent(held HeldSet, sourceSystem string) func(string) bool {
	present := parentPresentFor(l.st, held, sourceSystem)
	return func(parentID string) bool {
		l.mu.Lock()
		defer l.mu.Unlock()
		return present(parentID)
	}
}

func (l *routeLedger) orgAccessLost(opts Options, lost error, orgID, authURL string, epochs map[string]int64, at time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.orgBlocked[l.b.project.OrganizationID] = lost.Error()
	if opts.OnOrgAccessLost != nil {
		opts.OnOrgAccessLost(orgID, authURL, epochs, at)
	}
}

func (l *routeLedger) markFailedLocked(sp *routeSessionPlan, perm *PermanentError, at time.Time) error {
	l.st.MarkFailed(sp.file.SourceSystem, sp.file.SessionID, at, perm.Reason, perm.Rejected)
	if err := l.persist(func(s *Store, enrollment, projectID string) error {
		return s.PutFailed(enrollment, projectID, l.st.Failed[sp.key])
	}); err != nil {
		return err
	}
	recordSessionFailed(l.b, sp, perm, at, l.report, l.sum)
	return nil
}

func (l *routeLedger) failed(ctx context.Context, sp *routeSessionPlan, perm *PermanentError, at time.Time) (*routeStop, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := l.markFailedLocked(sp, perm, at); err != nil {
		return nil, err
	}
	if perm.Status == 0 {
		return nil, nil
	}
	if l.b.rejected++; l.b.rejected >= maxConsecutiveRejections {
		reason := fmt.Sprintf("the server rejected %d sessions in a row (last: %s); fix the cause and run `terma history upload --retry-failed`", l.b.rejected, perm.Reason)
		return &routeStop{skipReason: SkipSendFailed, reason: reason, settled: true}, nil
	}
	return nil, nil
}

func (l *routeLedger) recordSendFailure(ctx context.Context, sp *routeSessionPlan, sendErr error, at time.Time) (*routeStop, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	rec, ok := l.st.InProgress[sp.key]
	if !ok || l.b.struck {
		return &routeStop{skipReason: SkipSendFailed, reason: sendErr.Error()}, nil
	}
	if l.supervised && !rec.LastStrikeAt.IsZero() && at.Sub(rec.LastStrikeAt) < strikeCooldown {
		l.b.struck = true
		reason := fmt.Sprintf("%s (failed run %d of %d; a background retry counts at most once every %s)", sendErr.Error(), max(0, rec.Attempts), maxInProgressFailures, strikeCooldown)
		return &routeStop{skipReason: SkipSendFailed, reason: reason}, nil
	}
	rec.Attempts = max(0, rec.Attempts) + 1
	rec.UpdatedAt = at.UTC()
	rec.LastStrikeAt = at.UTC()
	if rec.Attempts < maxInProgressFailures {
		l.st.InProgress[sp.key] = rec
		if err := l.persistInProgress(sp.key, false); err != nil {
			return nil, err
		}
		l.b.struck = true
		reason := fmt.Sprintf("%s (failed run %d of %d; will be set aside after %d failed runs)", sendErr.Error(), rec.Attempts, maxInProgressFailures, maxInProgressFailures)
		return &routeStop{skipReason: SkipSendFailed, reason: reason}, nil
	}
	if err := l.markFailedLocked(sp, &PermanentError{Reason: sendErr.Error()}, at); err != nil {
		return nil, err
	}
	l.b.struck = true
	return nil, nil
}

func (l *routeLedger) emptied(sp *routeSessionPlan) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, failed := l.st.IsFailed(sp.key); failed || l.st.IsInProgress(sp.key) {
		delete(l.st.InProgress, sp.key)
		delete(l.st.Failed, sp.key)
		if err := l.persist(func(s *Store, enrollment, _ string) error {
			return s.DeleteSession(enrollment, sp.key)
		}); err != nil {
			return err
		}
	}
	l.sum.addSkippedSession(SkipEmptyAfterFilter, 1)
	l.report(sessionEvent(ProgressSessionSkipped, l.b, sp, SkipEmptyAfterFilter))
	return nil
}

func (l *routeLedger) done(sp *routeSessionPlan, idx, total, records int, bytes int64, offsets map[string]int64, at time.Time) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.st.MarkDone(sp.file.SourceSystem, sp.file.SessionID, at, records, bytes)
	l.st.SetStreamOffsets(sp.file.SourceSystem, sp.file.SessionID, offsets)
	if err := l.persist(func(s *Store, enrollment, projectID string) error {
		return s.PutDone(enrollment, projectID, l.st.Done[sp.key])
	}); err != nil {
		return err
	}
	l.b.rejected = 0
	l.b.struck = false
	l.sum.SentSessions++
	l.sum.SentRecords += records
	l.sum.SentBytes += bytes
	done := sessionEvent(ProgressSessionDone, l.b, sp, "")
	done.Index, done.Total, done.Records, done.Bytes = idx, total, records, bytes
	l.report(done)
	return nil
}

func (l *routeLedger) stopRoute(remaining int, stop *routeStop) {
	l.mu.Lock()
	defer l.mu.Unlock()
	stopRouteRetryable(l.b, remaining, stop.skipReason, stop.reason, BlockPhaseUpload, !stop.settled && !stop.terminal && retryableStop(stop.skipReason), l.report, l.sum)
}

type sessionQueue struct {
	opts           Options
	l              *routeLedger
	queue          []*routeSessionPlan
	pacer          *RoutePacer
	endpoint       string
	serverKey      string
	activeWindow   time.Duration
	maxReqBytes    int
	extraRemaining int
	userIDFor      func(routing.Project, string) string
	nowFn          func() time.Time
	held           HeldSet
}

func uploadSessionQueue(
	ctx context.Context,
	opts Options,
	st *RouteState,
	b *routeBucket,
	queue []*routeSessionPlan,
	pacer *RoutePacer,
	endpoint, serverKey string,
	activeWindow time.Duration,
	maxReqBytes, extraRemaining int,
	userIDFor func(routing.Project, string) string,
	nowFn func() time.Time,
	report func(ProgressEvent),
	orgBlocked map[string]string,
	sum *Summary,
	held HeldSet,
) (bool, error) {
	q := &sessionQueue{
		opts:           opts,
		l:              newRouteLedger(opts, st, b, report, orgBlocked, sum),
		queue:          queue,
		pacer:          pacer,
		endpoint:       endpoint,
		serverKey:      serverKey,
		activeWindow:   activeWindow,
		maxReqBytes:    maxReqBytes,
		extraRemaining: max(0, extraRemaining),
		userIDFor:      userIDFor,
		nowFn:          nowFn,
		held:           held,
	}
	return q.run(ctx)
}

func (q *sessionQueue) upload(ctx context.Context, i int) (*routeStop, error) {
	return uploadOneSession(ctx, q.opts, q.l, q.queue[i], q.pacer, q.endpoint, q.serverKey, q.activeWindow, q.maxReqBytes, i+1, len(q.queue), q.userIDFor, q.nowFn, q.held)
}

func (q *sessionQueue) run(ctx context.Context) (bool, error) {
	stopped, err := q.dispatch(ctx)
	if ferr := q.l.flush(); ferr != nil && err == nil {
		return true, ferr
	}
	return stopped, err
}

func (q *sessionQueue) dispatch(ctx context.Context) (bool, error) {
	settled := make([]bool, len(q.queue))
	var stop *routeStop
	if q.opts.Workers <= 1 || len(q.queue) < concurrentQueueMin {
		for i := range q.queue {
			s, err := q.upload(ctx, i)
			if err != nil {
				return true, err
			}
			if s != nil {
				stop, settled[i] = s, s.settled
				break
			}
			settled[i] = true
		}
	} else {
		var err error
		if stop, err = q.pool(ctx, settled); err != nil {
			return true, err
		}
	}
	if stop == nil {
		return false, nil
	}
	remaining := q.extraRemaining
	for _, ok := range settled {
		if !ok {
			remaining++
		}
	}
	q.l.stopRoute(remaining, stop)
	return true, nil
}

func (q *sessionQueue) pool(ctx context.Context, settled []bool) (*routeStop, error) {
	workCtx, cancelCause := context.WithCancelCause(ctx)
	defer cancelCause(nil)
	cancel := func() { cancelCause(errWorkerStopped) }
	finished := make([]chan struct{}, len(q.queue))
	position := make(map[string]int, len(q.queue))
	jobs := make(chan int, len(q.queue))
	for i, sp := range q.queue {
		finished[i] = make(chan struct{})
		position[sp.key] = i
		jobs <- i
	}
	close(jobs)
	var (
		mu       sync.Mutex
		firstErr error
		stop     *routeStop
		dropped  bool
		wg       sync.WaitGroup
	)
	record := func(i int, s *routeStop, err error) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case err != nil:
			abandoned := errors.Is(err, context.Canceled) && workCtx.Err() != nil && ctx.Err() == nil
			if firstErr == nil && !abandoned {
				firstErr = err
				cancel()
			}
		case s != nil:
			settled[i] = s.settled
			if stop == nil {
				stop = s
				cancel()
			}
		default:
			settled[i] = true
		}
	}
	for range min(q.opts.Workers, len(q.queue)) {
		wg.Go(func() {
			for i := range jobs {
				if p, ok := position[parentKey(q.queue[i])]; ok && p < i {
					select {
					case <-finished[p]:
					case <-workCtx.Done():
					}
				}
				if workCtx.Err() == nil {
					s, err := q.upload(workCtx, i)
					record(i, s, err)
				} else {
					mu.Lock()
					dropped = true
					mu.Unlock()
				}
				close(finished[i])
			}
		})
	}
	wg.Wait()
	if firstErr == nil && stop == nil && dropped {
		firstErr = ctx.Err()
	}
	return stop, firstErr
}
