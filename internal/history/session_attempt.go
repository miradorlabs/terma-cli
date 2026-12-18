package history

import (
	"context"
	"errors"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/config"
)

type attemptEnv struct {
	sp            *routeSessionPlan
	resolver      *cwdResolver
	policy        config.Policy
	resumeMax     time.Time
	preSnap       fileSnapshot
	beforeAttempt func(context.Context) error
}

type sessionAttempt struct {
	markedInProgress bool
	fromSend         bool
	stateSaveErr     error
	callbackErr      error
	err              error
	emittedRecs      int
	emittedBytes     int64
	offsets          map[string]int64
	dropped          int
}

func (a sessionAttempt) mismatched() bool {
	return !a.markedInProgress && (errors.Is(a.callbackErr, errCheckpointMismatch) || errors.Is(a.err, errCheckpointMismatch))
}

func (q *sessionQueue) runAttempt(ctx context.Context, e *attemptEnv, cp checkpointState) sessionAttempt {
	var a sessionAttempt
	b := q.l.b
	ck := newChunkCheckpointer(cp)
	chunker := newChunkWriterTarget(q.opts.MaxReqBytes, cp.target, func(ch Chunk) error {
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
		if err := q.pacer.Send(ctx, SendRequest{
			Endpoint:         q.endpoint,
			Path:             ch.Path,
			ProjectID:        b.project.ProjectID,
			Account:          q.opts.Account,
			ServerKey:        q.serverKey,
			Body:             ch.Body,
			BeforeAttempt:    e.beforeAttempt,
			FailOnSignInLost: q.opts.FailOnSignInLost,
			CheckSignInLost:  q.opts.CheckSignInLost,
		}); err != nil {
			a.callbackErr, a.fromSend = err, true
			return err
		}
		n, hash := ck.acked()
		if err := q.l.updateCheckpoint(e.sp, n, hash); err != nil {
			a.stateSaveErr = err
			return err
		}
		a.emittedRecs += ch.Records
		a.emittedBytes += int64(len(ch.Body))
		return nil
	})
	stampOpts := q.opts
	stampOpts.Version = cp.stamp
	present := q.l.parentPresent(q.held, e.sp.file.SourceSystem)
	allowed := func(id string) bool {
		return id == e.sp.file.ParentSessionID && e.sp.allowsParent(id)
	}
	readOpts := agents.HistoryReadOptions{
		IncludeSupplemental: true,
		AllowParent:         allowed,
		ParentPresent: func(id string) bool {
			return allowed(id) && present(id)
		},
		MaxRecordTime: e.resumeMax,
		AdmitPath:     e.resolver.admitPath(b.project.EnrollmentID),
	}
	commits := commitSession{timedOut: q.opts.slowCheckouts}
	streamErr := e.sp.source.ReadHistory(ctx, e.sp.file, readOpts, func(seg agents.HistorySegment) error {
		if q.opts.PlanFirst {
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		if seg.RecordCount == 0 && len(seg.Git) == 0 {
			return nil
		}
		target, ok := e.resolver.resolvePlanned(ctx, seg, e.sp.unknownCwds)
		if q.opts.PlanFirst {
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		if !ok || target.Project.EnrollmentID != b.project.EnrollmentID {
			commits.enrich(ctx, &seg, RouteTarget{}, e.resumeMax)
			return nil
		}
		commits.enrich(ctx, &seg, target, e.resumeMax)
		a.offsets = maxOffsets(a.offsets, seg.StreamOffsets)
		prepared, n := prepareSegmentForUpload(seg, q.opts.Filter, e.policy, buildStampOptions(stampOpts, target), e.resumeMax)
		if n == 0 || prepared.Empty() {
			return nil
		}
		return chunker.AddPrepared(prepared)
	})
	if streamErr == nil {
		streamErr = chunker.Flush()
	}
	if streamErr == nil {
		if err := ck.verifyEOF(); err != nil {
			a.callbackErr, streamErr = err, err
		}
	}
	a.err = streamErr
	a.dropped = chunker.Dropped()
	return a
}
