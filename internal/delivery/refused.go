package delivery

import (
	"context"
	"errors"
	"math/bits"
	"net/http"
	"time"

	"github.com/miradorlabs/terma-cli/internal/sendas"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

const (
	refusedRetry = time.Hour
	maxRefusals  = 24
)

type shipment struct {
	raw, wire []spool.Event
}

func (s shipment) cut(lo, hi int) shipment { return shipment{s.raw[lo:hi], s.wire[lo:hi]} }

func (s *shipment) add(o shipment) {
	s.raw = append(s.raw, o.raw...)
	s.wire = append(s.wire, o.wire...)
}

type sendFunc = func(context.Context, []spool.Event) ([]spool.Event, error)

type shipped struct {
	accepted int
	unsent   []spool.Event
	refused  []spool.Event
	err      error
}

func refusedContent(err error) bool {
	ingest, ok := errors.AsType[*IngestError](err)
	return ok && !ingest.KeyRefused() && !ingest.Retired() && ingest.Status != http.StatusTooManyRequests
}

func ship(ctx context.Context, send sendFunc, all shipment, failedBefore bool) shipped {
	var fresh, suspects shipment
	for i, e := range all.raw {
		if one := all.cut(i, i+1); e.Refusals > 0 {
			suspects.add(one)
		} else {
			fresh.add(one)
		}
	}
	var out shipped
	if n := len(fresh.raw); n > 0 {
		_, out.err = send(ctx, fresh.wire)
		switch {
		case out.err == nil:
			out.accepted = n
		case failedBefore && n > 1 && refusedContent(out.err):
			out.sendApart(ctx, send, fresh)
		default:
			out.unsent = fresh.raw
		}
	}
	for i, e := range suspects.raw {
		if out.err != nil {
			out.unsent = append(out.unsent, e)
			continue
		}
		switch _, err := send(ctx, suspects.wire[i:i+1]); {
		case err == nil:
			out.accepted++
		case refusedContent(err):
			out.refused = append(out.refused, e)
		default:
			out.unsent = append(out.unsent, e)
			out.err = err
		}
	}
	return out
}

func (o *shipped) sendApart(ctx context.Context, send sendFunc, all shipment) {
	n := len(all.raw)
	refusals := 0
	pending := []shipment{all.cut(0, n/2), all.cut(n/2, n)}
	for len(pending) > 0 {
		part := pending[0]
		_, err := send(ctx, part.wire)
		if err == nil {
			o.accepted += len(part.raw)
			pending = pending[1:]
			continue
		}
		if refusals++; !refusedContent(err) || o.accepted == 0 && refusals > bits.Len(uint(n))+1 {
			break
		}
		pending = pending[1:]
		if half := len(part.raw) / 2; half > 0 {
			pending = append([]shipment{part.cut(0, half), part.cut(half, len(part.raw))}, pending...)
		} else {
			o.refused = append(o.refused, part.raw[0])
		}
	}
	for _, part := range pending {
		o.unsent = append(o.unsent, part.raw...)
	}
	if o.accepted == 0 {
		o.unsent, o.refused = all.raw, nil
		return
	}
	o.err = nil
}

func (p *pass) keepRefused(out shipped) []spool.Event {
	now := p.r.currentTime()
	keep := out.unsent
	for _, e := range out.refused {
		if out.accepted > 0 {
			e.Refusals++
		}
		e.RefusedAt = now
		if e.Refusals >= maxRefusals && p.s.CountLost(sendas.LostRefused, 1) == nil {
			p.res.Refused++
			continue
		}
		keep = append(keep, e)
	}
	return keep
}
