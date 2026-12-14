package history

import (
	"context"
	"errors"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

type attemptEnv struct {
	opts          Options
	l             *routeLedger
	sp            *routeSessionPlan
	pacer         *RoutePacer
	endpoint      string
	serverKey     string
	maxReqBytes   int
	userIDFor     func(routing.Project, string) string
	nowFn         func() time.Time
	held          HeldSet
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

func (e *attemptEnv) run(ctx context.Context, cp checkpointState) sessionAttempt {
	var a sessionAttempt
	b := e.l.b
	ck := newChunkCheckpointer(cp)
	chunker := newChunkWriterTarget(e.maxReqBytes, cp.target, func(ch Chunk) error {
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
			if err := e.l.markInProgress(e.sp, e.nowFn(), e.preSnap.modTime, cp); err != nil {
				a.stateSaveErr = err
				return err
			}
			a.markedInProgress = true
		}
		if err := e.pacer.Send(ctx, SendRequest{
			Endpoint:         e.endpoint,
			Path:             ch.Path,
			ProjectID:        b.project.ProjectID,
			Account:          e.opts.Account,
			ServerKey:        e.serverKey,
			Body:             ch.Body,
			BeforeAttempt:    e.beforeAttempt,
			FailOnSignInLost: e.opts.FailOnSignInLost,
			CheckSignInLost:  e.opts.CheckSignInLost,
		}); err != nil {
			a.callbackErr, a.fromSend = err, true
			return err
		}
		n, hash := ck.acked()
		if err := e.l.updateCheckpoint(e.sp, n, hash); err != nil {
			a.stateSaveErr = err
			return err
		}
		a.emittedRecs += ch.Records
		a.emittedBytes += int64(len(ch.Body))
		return nil
	})
	stampOpts := e.opts
	stampOpts.Version = cp.stamp
	readOpts := agents.HistoryReadOptions{
		IncludeSupplemental: true,
		ParentPresent:       e.l.parentPresent(e.held, e.sp.file.SourceSystem),
		MaxRecordTime:       e.resumeMax,
		AdmitPath:           e.resolver.admitPath(b.project.EnrollmentID),
	}
	streamErr := e.sp.source.ReadHistory(ctx, e.sp.file, readOpts, func(seg agents.HistorySegment) error {
		if e.opts.PlanFirst {
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		if seg.RecordCount == 0 {
			return nil
		}
		target, ok := e.resolver.resolvePlanned(ctx, seg, e.sp.unknownCwds)
		if e.opts.PlanFirst {
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		if !ok || target.Project.EnrollmentID != b.project.EnrollmentID {
			return nil
		}
		a.offsets = maxOffsets(a.offsets, seg.StreamOffsets)
		prepared, n := prepareSegmentForUpload(seg, e.opts.Filter, e.policy, buildStampOptions(stampOpts, target, e.userIDFor), e.resumeMax)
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
