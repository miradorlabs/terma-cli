package delivery

import (
	"errors"
	"net/http"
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

type shipment struct{ raw, events []spool.Event }

func (s shipment) cut(lo, hi int) shipment { return shipment{s.raw[lo:hi], s.events[lo:hi]} }

func (s *shipment) add(o shipment) {
	s.raw = append(s.raw, o.raw...)
	s.events = append(s.events, o.events...)
}

type shipped struct {
	accepted int
	undone   []spool.Event
	err      error
}

type sendFunc func(shipment) (sent int, err error)

func refusedContent(err error) bool {
	ingest, ok := errors.AsType[*IngestError](err)
	return ok && !ingest.KeyRefused() && !ingest.Retired() && ingest.Status != http.StatusTooManyRequests
}

func ship(send sendFunc, all shipment, failedBefore bool, now time.Time) shipped {
	var fresh, refusedBefore shipment
	for i, e := range all.raw {
		if one := all.cut(i, i+1); e.RefusedAt.IsZero() {
			fresh.add(one)
		} else {
			refusedBefore.add(one)
		}
	}
	var out shipped
	if n := len(fresh.raw); n > 0 {
		sent, err := send(fresh)
		switch {
		case err == nil:
			out.accepted = sent
		case failedBefore && n > 1 && refusedContent(err):
			out.search(send, fresh, now)
		default:
			out.undone, out.err = fresh.raw, err
		}
	}
	for i, e := range refusedBefore.raw {
		if out.err != nil || i >= barrenLimit {
			out.undone = append(out.undone, refusedBefore.raw[i:]...)
			break
		}
		sent, err := send(refusedBefore.cut(i, i+1))
		out.accepted += sent
		if err != nil {
			e.RefusedAt = now
			out.undone = append(out.undone, e)
			if !refusedContent(err) {
				out.err = err
			}
		}
	}
	return out
}

func (o *shipped) search(send sendFunc, all shipment, now time.Time) {
	half := len(all.raw) / 2
	pending := []shipment{all.cut(0, half), all.cut(half, len(all.raw))}
	var refused []spool.Event
	failures := 0
	for tries := 0; len(pending) > 0 && tries < searchLimit; tries++ {
		part := pending[0]
		pending = pending[1:]
		if o.accepted == 0 && failures >= barrenHalving && len(part.raw) > 1 {
			pending = slices.Insert(pending, 0, part.cut(1, len(part.raw)))
			part = part.cut(0, 1)
		}
		sent, err := send(part)
		if err == nil {
			o.accepted += sent
			continue
		}
		o.err = err
		if n := len(part.raw); n == 1 && refusedContent(err) {
			refused = append(refused, part.raw[0])
		} else if refusedContent(err) {
			pending = slices.Insert(pending, 0, part.cut(0, n/2), part.cut(n/2, n))
		} else {
			pending = slices.Insert(pending, 0, part)
			break
		}
		if failures++; o.accepted == 0 && failures >= barrenLimit {
			break
		}
	}
	for _, part := range pending {
		o.undone = append(o.undone, part.raw...)
	}
	if o.accepted > 0 {
		for i := range refused {
			refused[i].RefusedAt = now
		}
		if refusedContent(o.err) {
			o.err = nil
		}
	}
	o.undone = append(o.undone, refused...)
}
