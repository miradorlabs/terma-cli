package delivery

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"time"

	"github.com/miradorlabs/terma-cli/internal/spool"
)

const (
	refusedRetry  = time.Hour
	lastHours     = 2 * time.Hour
	searchLimit   = 16
	searchTime    = 15 * time.Second
	barrenLimit   = 4
	barrenHalving = 2
)

type shipped struct {
	accepted, extra int
	undone          []spool.Event
	refusal, err    error
}

type sendFunc func(context.Context, []spool.Event) (allowed []spool.Event, err error)

func refusedContent(err error) bool {
	ingest, ok := errors.AsType[*IngestError](err)
	return ok && !ingest.KeyRefused() && !ingest.Retired() && !ingest.RetryLater
}

func setAside(e spool.Event, now time.Time) bool {
	return now.Before(e.RefusedAt.Add(refusedRetry)) && now.Before(lastTry(e))
}

func lastTry(e spool.Event) time.Time {
	return cmp.Or(e.EnqueuedAt, e.Time).Add(spool.MaxAge - lastHours)
}

func ship(ctx context.Context, flushEnd time.Time, send sendFunc, all []spool.Event, failedBefore bool, spent int, now time.Time) shipped {
	var fresh, refusedBefore []spool.Event
	for _, e := range all {
		if e.RefusedAt.IsZero() || !now.Before(lastTry(e)) {
			fresh = append(fresh, e)
		} else {
			refusedBefore = append(refusedBefore, e)
		}
	}
	out := shipped{extra: spent}
	searchCtx, cancel := inSpareTime(ctx, flushEnd)
	defer func() { cancel() }()
	if len(fresh) > 0 {
		allowed, err := send(ctx, fresh)
		cancel()
		searchCtx, cancel = inSpareTime(ctx, flushEnd)
		switch {
		case err == nil:
			out.accepted = len(allowed)
		case failedBefore && len(allowed) > 1 && refusedContent(err):
			out.err = err
			out.search(searchCtx, send, allowed, now)
		default:
			out.undone, out.err = allowed, err
		}
	}
	goOn := out.err == nil || failedBefore && refusedContent(out.err)
	var again []spool.Event
	for i, e := range refusedBefore {
		reqCtx := searchCtx
		if i == 0 && len(fresh) == 0 {
			reqCtx = ctx
		}
		late := out.spent(reqCtx)
		if !goOn || len(again) >= barrenLimit || late {
			if late {
				refusedBefore[i].RefusedAt = time.Time{}
			}
			out.undone = append(out.undone, refusedBefore[i:]...)
			break
		}
		allowed, err := out.try(reqCtx, send, refusedBefore[i:i+1])
		switch {
		case err == nil:
			continue
		case refusedContent(err):
			e.RefusedAt, out.refusal = now, err
		default:
			e.RefusedAt, out.err, goOn = time.Time{}, err, false
		}
		if len(allowed) > 0 {
			again = append(again, e)
		}
	}
	if goOn && out.err != nil && len(fresh) == 1 && out.accepted > 0 {
		out.undone[0].RefusedAt = now
		out.refusal, out.err = out.err, nil
	}
	out.undone = append(out.undone, again...)
	return out
}

func inSpareTime(ctx context.Context, flushEnd time.Time) (context.Context, context.CancelFunc) {
	limit := searchTime
	if !flushEnd.IsZero() {
		limit = min(limit, time.Until(flushEnd)-sendTimeout)
	}
	return context.WithTimeout(ctx, limit)
}

func (o *shipped) spent(ctx context.Context) bool { return o.extra >= searchLimit || ctx.Err() != nil }

func (o *shipped) try(ctx context.Context, send sendFunc, events []spool.Event) ([]spool.Event, error) {
	o.extra++
	allowed, err := send(ctx, events)
	if err == nil {
		o.accepted += len(allowed)
	}
	return allowed, err
}

func (o *shipped) search(ctx context.Context, send sendFunc, all []spool.Event, now time.Time) {
	half := len(all) / 2
	pending := [][]spool.Event{all[:half], all[half:]}
	var refused []spool.Event
	failures := 0
	for len(pending) > 0 && !o.spent(ctx) {
		part := pending[0]
		pending = pending[1:]
		if o.accepted == 0 && failures >= barrenHalving && len(part) > 1 {
			pending = slices.Insert(pending, 0, part[1:])
			part = part[:1]
		}
		part, err := o.try(ctx, send, part)
		if err == nil {
			continue
		}
		o.err = err
		if !refusedContent(err) {
			pending = slices.Insert(pending, 0, part)
			break
		}
		if n := len(part); n == 1 {
			refused = append(refused, part[0])
		} else {
			pending = slices.Insert(pending, 0, part[:n/2], part[n/2:])
		}
		if failures++; o.accepted == 0 && failures >= barrenLimit {
			break
		}
	}
	for _, part := range pending {
		o.undone = append(o.undone, part...)
	}
	if o.accepted > 0 {
		for i := range refused {
			refused[i].RefusedAt = now
		}
		if refusedContent(o.err) {
			if len(o.undone)+len(refused) > 0 {
				o.refusal = o.err
			}
			o.err = nil
		}
	}
	o.undone = append(o.undone, refused...)
}
