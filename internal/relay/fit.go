package relay

import (
	"strconv"

	"google.golang.org/protobuf/proto"
)

const (
	maxOTLPBody   = 4 << 20
	maxQueuedBody = maxOTLPBody - 64<<10
)

const tooLarge = "too_large"

func fit(p *part) []*part {
	if p.records < 2 || proto.Size(p.msg) <= maxQueuedBody {
		return []*part{p}
	}
	seen := 0
	halves := partitionPart(p, func(timeInterval) string {
		seen++
		return strconv.FormatBool(seen > p.records/2)
	})
	if len(halves) < 2 {
		return halves
	}
	return append(fit(halves[0]), fit(halves[1])...)
}

func (s *sender) setAside(e entry, detail string) {
	s.r.stats.dropped(e.signal, "upstream_"+detail, e.records)
	if detail == tooLarge {
		s.r.recordLosses(map[string]int{tooLarge: e.records}, s.r.opts.Now())
	}
	s.r.warnf("upstream %s refused %d %s: %s", s.name, e.records, e.signal, detail)
	s.buryFile(e)
}
