package delivery

import (
	"errors"
	"slices"
	"time"

	"github.com/miradorlabs/terma-cli/internal/spool"
)

const (
	refusedRetry  = time.Hour
	searchLimit   = 16
	barrenLimit   = 4
	barrenHalving = 2
)

type shipped struct {
	accepted, requests int
	refused            bool
	undone             []spool.Event
	err                error
}

type sendFunc func([]spool.Event) (allowed []spool.Event, err error)

func refusedContent(err error) bool {
	ingest, ok := errors.AsType[*IngestError](err)
	return ok && !ingest.KeyRefused() && !ingest.Retired() && !ingest.RetryLater
}

func ship(send sendFunc, all []spool.Event, failedBefore bool, now time.Time) shipped {
	var fresh, refusedBefore []spool.Event
	for _, e := range all {
		if e.RefusedAt.IsZero() {
			fresh = append(fresh, e)
		} else {
			refusedBefore = append(refusedBefore, e)
		}
	}
	var out shipped
	if len(fresh) > 0 {
		allowed, err := out.try(send, fresh)
		switch {
		case err == nil:
		case failedBefore && len(allowed) > 1 && refusedContent(err):
			out.search(send, allowed, now)
		default:
			out.undone, out.err = allowed, err
		}
	}
	var again []spool.Event
	for i, e := range refusedBefore {
		if out.err != nil || i >= barrenLimit || out.requests > searchLimit {
			out.undone = append(out.undone, refusedBefore[i:]...)
			break
		}
		allowed, err := out.try(send, refusedBefore[i:i+1])
		if err != nil && len(allowed) > 0 {
			e.RefusedAt, out.refused = now, true
			again = append(again, e)
		}
		if err != nil && !refusedContent(err) {
			out.err = err
		}
	}
	out.undone = append(out.undone, again...)
	return out
}

func (o *shipped) try(send sendFunc, events []spool.Event) ([]spool.Event, error) {
	o.requests++
	allowed, err := send(events)
	if err == nil {
		o.accepted += len(allowed)
	}
	return allowed, err
}

func (o *shipped) search(send sendFunc, all []spool.Event, now time.Time) {
	half := len(all) / 2
	pending := [][]spool.Event{all[:half], all[half:]}
	var refused []spool.Event
	failures := 0
	for len(pending) > 0 && o.requests <= searchLimit {
		part := pending[0]
		pending = pending[1:]
		if o.accepted == 0 && failures >= barrenHalving && len(part) > 1 {
			pending = slices.Insert(pending, 0, part[1:])
			part = part[:1]
		}
		part, err := o.try(send, part)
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
		o.refused = true
		for i := range refused {
			refused[i].RefusedAt = now
		}
		if refusedContent(o.err) {
			o.err = nil
		}
	}
	o.undone = append(o.undone, refused...)
}
