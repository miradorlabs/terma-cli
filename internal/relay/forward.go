package relay

import (
	"strings"
	"sync"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/miradorlabs/terma-cli/internal/relay/claim"
)

const (
	sendTimeout       = 15 * time.Second
	maxMergeBytes     = 4 << 20
	maxMergeFiles     = 64
	mergeStep         = 4
	minBackoff        = time.Second
	maxBackoff        = 2 * time.Minute
	maxRetryAfter     = 10 * time.Minute
	refusedBackoff    = 5 * time.Minute
	maxRefusedBackoff = time.Hour
	keylessRetry      = time.Minute
	idleWait          = 30 * time.Second
)

type sender struct {
	r    *Relay
	dir  string
	name string
	wake chan struct{}

	mu      sync.Mutex
	queue   map[Signal][]entry
	keyless bool

	refused  map[string]*refusedEntry
	probed   map[Signal]time.Time
	paused   map[Signal]time.Time
	accepted map[Signal]time.Time

	route route

	project     *projectRoute
	stateChange chan struct{}
	blocked     bool
	stateID     string
	gen         int64
	scanAfter   map[Signal]string
	scanFound   bool
	scanWait    bool
}

func (r *Relay) sender(rt route) *sender {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := r.senders[rt]
	if s == nil {
		s = &sender{r: r, route: rt, dir: r.outbox.routeDir(rt), name: rt.String(), wake: make(chan struct{}, 1), queue: map[Signal][]entry{}}
		r.senders[rt] = s
		r.wg.Add(1)
		go s.loop()
	}
	return s
}

func (r *Relay) enqueue(c claim.Claim, p *part, at time.Time) {
	rt := routeOf(p.account, c)
	body, err := proto.Marshal(p.msg)
	if err != nil {
		r.stats.dropped(p.signal, "encode_failed", p.records)
		return
	}
	e := newEntry(at, p.signal, p.records)
	if err := r.outbox.put(rt, c.Repository, e, body); err != nil {
		r.stats.dropped(p.signal, "outbox_write_failed", p.records)
		r.warnf("outbox %s: %v; dropped %d %s", rt, err, p.records, p.signal)
		return
	}
	s := r.sender(rt)
	s.push(e)
	s.poke()
}

func (s *sender) poke() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *sender) busy() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, q := range s.queue {
		if len(q) > 0 {
			return !s.keyless
		}
	}
	return false
}

func (s *sender) setKeyless(v bool) {
	s.mu.Lock()
	s.keyless = v
	if s.project != nil {
		s.blocked = v
	}
	s.mu.Unlock()
}

func (s *sender) loop() {
	defer s.r.wg.Done()
	ctx := s.r.sendCtx
	backoff := time.Duration(0)
	single := false
	failures, alone := map[Signal]int{}, map[Signal]int{}
	mergeBytes := maxMergeBytes
	var c claim.Claim
	if s.project == nil {
		c = claim.Claim{ProjectID: s.route.project, Tool: s.route.toolLabel(), Repository: s.r.outbox.identity(s.route), Account: s.route.account}
	}
	stopping := func() bool {
		select {
		case <-s.r.stopping:
			return true
		default:
			return false
		}
	}
	resetScan := func() {
		backoff = 0
		s.scanAfter = nil
		s.scanFound = false
		s.scanWait = false
		s.mu.Lock()
		s.paused = nil
		s.mu.Unlock()
	}
	sleep := func(d time.Duration) bool {
		t := time.NewTimer(d)
		defer t.Stop()
		wake := s.wake
		if backoff > 0 {
			wake = nil
		}
		stop := s.r.stopping
		if stopping() {
			stop = nil
		}
		select {
		case <-ctx.Done():
			return false
		case <-t.C:
		case <-wake:
		case <-s.stateChange:
			resetScan()
		case <-stop:
			if backoff > 0 {
				return false
			}
		}
		return true
	}
	for ctx.Err() == nil {
		select {
		case <-s.stateChange:
			resetScan()
		default:
		}
		limit := maxMergeFiles
		if single {
			limit = 1
		}
		s.retryOldestRefused(probeEvery)
		entries, idle := s.nextBatch(limit)
		entries = s.withoutRefused(entries, alone)
		if len(entries) == 0 {
			if idle == 0 || idle == idleWait && s.retryOldestRefused(s.idleQuiet()) {
				continue
			}
			if stopping() {
				return
			}
			if !sleep(idle) {
				return
			}
			continue
		}
		pol, ok := s.resolveBatchPolicy(c)
		if !ok {
			s.setKeyless(true)
			if stopping() || !sleep(keylessRetry) {
				return
			}
			continue
		}
		s.setKeyless(false)
		if s.project == nil && pol.Unadmitted {
			for _, e := range entries {
				s.r.stats.dropped(e.signal, "policy_repository", e.records)
			}
			s.removeFiles(entries)
			continue
		}
		batch, body, err := s.take(entries, mergeBytes)
		if err != nil {
			if !sleep(minBackoff) {
				return
			}
			continue
		}
		size := len(body)
		body, tl := s.r.filterQueued(batch[0].signal, body, pol, s.project)
		if pol.Signals != nil && !contains(pol.Signals, string(batch[0].signal)) {
			single = false
			records := 0
			for _, e := range batch {
				records += e.records
			}
			s.r.stats.dropped(batch[0].signal, "policy_signal_or_content", records)
			s.removeFiles(batch)
			continue
		}
		if body == nil {
			if tl.corrupt && len(batch) > 1 {
				single = true
				continue
			}
			single = false
			records := 0
			for _, e := range batch {
				records += e.records
			}
			s.r.stats.dropped(batch[0].signal, "policy_signal_or_content", records)
			s.removeFiles(batch)
			continue
		}
		began := time.Now()
		out, wait, detail, rejected := s.postBatch(ctx, pol, batch, body)
		took := time.Since(began)
		switch out {
		case sent:
			s.r.count(batch[0].signal, tl)
			records := 0
			for _, e := range batch {
				records += e.records
			}
			s.r.stats.forwarded(batch[0].signal, records)
			if rejected > 0 {
				s.r.stats.add("upstream_rejected."+string(batch[0].signal), int(rejected))
			}
			s.removeFiles(batch)
			if rejected == 0 {
				s.delivered(batch[0].signal)
			}
			single, backoff = false, 0
			failures[batch[0].signal], alone[batch[0].signal] = 0, max(0, alone[batch[0].signal]-1)
			mergeBytes = max(mergeBytes, mergeAfter(size, took))
		case aborted:
			continue
		case refused:
			if len(batch) > 1 {
				single = true
				continue
			}
			single = false
			s.r.stats.dropped(batch[0].signal, "upstream_"+detail, batch[0].records)
			s.r.warnf("upstream %s refused %d %s: %s", s.name, batch[0].records, batch[0].signal, detail)
			s.buryFile(batch[0])
		case keyless:
			s.setKeyless(true)
			backoff = 0
			if strings.HasPrefix(detail, signInErrPrefix) {
				s.r.warnf("relay %s: %s; waiting for a sign-in", s.name, detail)
			} else if s.r.opts.Logf != nil {
				s.r.opts.Logf("relay %s: %s; waiting", s.name, detail)
			}
			if stopping() || !sleep(keylessRetry) {
				return
			}
		case retry:
			if ctx.Err() != nil {
				return
			}
			if !validOTLPBody(batch[0].signal, body) {
				if len(batch) > 1 {
					single = true
					continue
				}
				single = false
				s.r.stats.dropped(batch[0].signal, "outbox_unreadable", batch[0].records)
				s.buryFile(batch[0])
				continue
			}
			if took >= sendTimeout && len(batch) > 1 {
				mergeBytes = size / mergeStep
			}
			s.r.stats.add("upstream_retries", 1)
			s.r.warnf("upstream %s: %s; retrying", s.name, detail)
			if stopping() {
				return
			}
			if wait == 0 {
				before := s.wasRefused(batch[0])
				if s.failing(batch[0].signal) {
					failures[batch[0].signal] = stuckAttempts
				} else if !before {
					failures[batch[0].signal]++
				}
				if !time.Now().Before(lastTry(batch[0])) {
					alone[batch[0].signal] = 0
				} else if len(batch) > 1 && failures[batch[0].signal] >= stuckAttempts {
					alone[batch[0].signal] = len(batch)
				} else if before || failures[batch[0].signal] >= stuckAttempts {
					alone[batch[0].signal] = max(0, alone[batch[0].signal]-1)
					if s.stepAside(batch[0]) {
						backoff = 0
					}
				}
			}
			backoff = nextBackoff(backoff, wait)
			if !sleep(jitter(backoff, wait)) {
				return
			}
		}
	}
}

func mergeAfter(size int, took time.Duration) int {
	grow := min(mergeStep, float64(sendTimeout/2)/float64(took))
	return min(maxMergeBytes, int(float64(size)*grow))
}

func (s *sender) take(entries []entry, mergeBytes int) ([]entry, []byte, error) {
	first := entries[0]
	body, err := s.readFile(first)
	if err != nil {
		s.r.stats.dropped(first.signal, "outbox_unreadable", first.records)
		s.buryFile(first)
		return nil, nil, err
	}
	batch := []entry{first}
	bodies := [][]byte{body}
	size := len(body)
	for _, e := range entries[1:] {
		if len(batch) >= maxMergeFiles || e.signal != first.signal {
			break
		}
		b, err := s.readFile(e)
		if err != nil || size+len(b) > mergeBytes {
			break
		}
		batch = append(batch, e)
		bodies = append(bodies, b)
		size += len(b)
	}
	if len(batch) == 1 {
		return batch, body, nil
	}
	merged, err := mergeBodies(first.signal, bodies)
	if err != nil {
		return batch[:1], body, nil
	}
	return batch, merged, nil
}

type outcome int

const (
	sent outcome = iota
	retry
	refused
	keyless
	aborted
)
