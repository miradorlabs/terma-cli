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
	var buffered Chunk
	m := e.sp.review
	lookahead := m != nil && m.transfer != nil && !m.transfer.lost
	var loss bool
	chunker := newChunkWriterTarget(q.opts.MaxReqBytes, cp.target, func(ch Chunk) error {
		if !lookahead {
			return q.transmit(ctx, e, cp, ck, &a, ch, false)
		}
		if buffered.Body != nil {
			if err := q.transmit(ctx, e, cp, ck, &a, buffered, false); err != nil {
				return err
			}
		}
		buffered = ch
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
	if m != nil {
		readOpts.OnLoss = func() { loss = true }
	}
	streamErr := e.sp.source.ReadHistory(ctx, e.sp.file, readOpts, func(seg agents.HistorySegment) error {
		if q.opts.PlanFirst {
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		if seg.RecordCount == 0 {
			return nil
		}
		target, ok := e.resolver.resolvePlanned(ctx, seg, e.sp.unknownCwds)
		if q.opts.PlanFirst {
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		if !ok || target.Project.EnrollmentID != b.project.EnrollmentID {
			return nil
		}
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
	if m != nil && m.transfer != nil {
		match := streamErr == nil && !loss && chunker.Dropped() == 0 && e.resumeMax.IsZero()
		chain := ck.running
		if buffered.Body != nil {
			chain = nextChainHash(chain, buffered.Path, buffered.Body)
		}
		if !match || hexChain(chain) != m.content {
			if ctx.Err() == nil && a.stateSaveErr == nil && !a.fromSend && !errors.Is(a.callbackErr, errCheckpointMismatch) {
				if err := m.transfer.retire(); err != nil {
					a.stateSaveErr = err
					streamErr = err
				}
			}
		}
		if streamErr == nil && buffered.Body != nil {
			streamErr = q.transmit(ctx, e, cp, ck, &a, buffered, true)
		}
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
