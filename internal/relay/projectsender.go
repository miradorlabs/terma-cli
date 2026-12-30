package relay

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/sendas"
)

func (r *Relay) projectSender(rt projectRoute) *sender {
	r.mu.Lock()
	defer r.mu.Unlock()
	if s := r.projectSenders[rt]; s != nil {
		return s
	}
	s := &sender{r: r, project: &rt, dir: r.outbox.projectDir(rt), name: rt.String(), queue: map[Signal][]entry{}, wake: make(chan struct{}, 1), stateChange: make(chan struct{}, 1)}
	r.projectSenders[rt] = s
	r.wg.Add(1)
	go s.loop()
	return s
}
func (r *Relay) enqueueProject(q Queued, tool string, p *part) {
	if err := r.saveProject(q, tool, p); err != nil {
		r.stats.dropped(p.signal, "outbox_write_failed", p.records)
		r.warnf("outbox %v; dropped %d %s", err, p.records, p.signal)
	}
}

type earlySaves struct {
	r     *Relay
	until time.Time
}

func (s *earlySaves) open() bool { return time.Now().Before(s.until) }

func (s *earlySaves) save(v verdict, p *part) bool {
	if s.r.dress(v.pol, p, v.q.Project, v.c, v.how) && s.r.saveProject(*v.q, v.c.Tool, p) != nil {
		s.until = time.Time{}
		return false
	}
	return true
}

func (r *Relay) saveProject(q Queued, tool string, p *part) error {
	q.Account = cmp.Or(q.Account, p.account)
	rt := projectRoute{q.Account, q.Enrollment, cmp.Or(tool, noTool)}
	body, err := proto.Marshal(p.msg)
	if err != nil {
		r.stats.dropped(p.signal, "encode_failed", p.records)
		return nil
	}
	e := newEntry(nonZeroTime(p.arrived, r.opts.Now()), p.signal, p.records)
	e.q = q
	if err := r.outbox.putProject(rt, q, e, body); err != nil {
		return fmt.Errorf("%s: %w", rt, err)
	}
	s := r.projectSender(rt)
	s.push(e)
	s.mu.Lock()
	blocked := s.blocked
	s.keyless = s.keyless && blocked
	s.mu.Unlock()
	if !blocked {
		s.poke()
	}
	return nil
}
func (s *sender) readFile(e entry) ([]byte, error) {
	data, err := os.ReadFile(filepath.Join(s.dir, e.name))
	if err != nil || s.project == nil {
		return data, err
	}
	if _, body, ok := bytes.Cut(data, []byte("\n")); ok {
		return body, nil
	}
	return nil, errors.New("a queued part without its destination")
}
func (s *sender) removeFiles(batch []entry) {
	for _, e := range batch {
		_ = config.Remove(filepath.Join(s.dir, e.name))
	}
	s.forget(batch)
}
func (s *sender) buryFile(e entry) {
	dead, src := filepath.Join(s.r.outbox.dir, deadDir), filepath.Join(s.dir, e.name)
	if os.MkdirAll(dead, 0o700) != nil || config.Rename(src, filepath.Join(dead, strings.ReplaceAll(s.name, "/", "-")+"-"+e.name)) != nil {
		_ = config.Remove(src)
	}
	s.forget([]entry{e})
}
func (s *sender) dropMatching(match func(entry) bool, why, blocker string) {
	s.mu.Lock()
	var es []entry
	for sig, q := range s.queue {
		s.queue[sig] = slices.DeleteFunc(q, func(e entry) bool {
			if match(e) {
				es = append(es, e)
				delete(s.refused, e.name)
				s.r.dropStats(e.signal, why, blocker, e.records)
				return true
			}
			return false
		})
	}
	s.mu.Unlock()
	for _, e := range es {
		_ = config.Remove(filepath.Join(s.dir, e.name))
	}
}
func (s *sender) checkEntry(rc Rechecker, e entry) Verdict {
	v := rc.Entry(e.q)
	if v.Verdict == Discard {
		s.r.dropStats(e.signal, v.Why.reason(), v.Blocker, e.records)
		s.removeFiles([]entry{e})
	}
	return v.Verdict
}
func (s *sender) checkProjectWaits(rc Rechecker) (discarded, waited bool) {
	tw, waits := rc.ProjectWaits()
	if waits && tw.Verdict == Discard {
		s.dropMatching(func(entry) bool { return true }, tw.Why.reason(), tw.Blocker)
		return true, false
	}
	return false, waits
}
func entryCmp(e entry, name string) int { return strings.Compare(e.name, name) }
func (s *sender) nextAfter(after map[Signal]string, only Signal) (best entry, found bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	for sig, q := range s.queue {
		if only != "" && sig != only || len(q) == 0 {
			continue
		}
		i := 0
		if cur := after[sig]; cur != "" {
			idx, eq := slices.BinarySearchFunc(q, cur, entryCmp)
			i = idx
			if eq {
				i++
			}
		}
		for i < len(q) && s.waitsLocked(q[i], now) {
			i++
		}
		if i < len(q) && (!found || q[i].name < best.name) {
			best, found = q[i], true
		}
	}
	return best, found
}
func (s *sender) resolveUnread(e *entry) (ready, wait bool) {
	switch q, err := readProjectHeader(filepath.Join(s.dir, e.name), s.project.account); {
	case errors.Is(err, os.ErrNotExist):
		s.forget([]entry{*e})
	case errors.Is(err, errCorruptHeader):
		s.r.stats.dropped(e.signal, "outbox_unreadable", e.records)
		s.buryFile(*e)
	case err != nil:
		return false, true
	default:
		e.q, e.unread = q, false
		s.mu.Lock()
		if i, hit := slices.BinarySearchFunc(s.queue[e.signal], e.name, entryCmp); hit {
			s.queue[e.signal][i] = *e
		}
		s.mu.Unlock()
		return true, false
	}
	return false, false
}
func (s *sender) nextBatch(limit int) ([]entry, time.Duration) {
	if s.project == nil {
		return s.next(limit), idleWait
	}
	deferred := s.deferred()
	if _, has := s.nextAfter(nil, ""); !has {
		s.scanAfter = nil
		s.scanFound = false
		s.scanWait = false
		if len(deferred) == 0 {
			return nil, idleWait
		}
	}
	if !s.r.projects() || !s.r.laneActive(s.project.account) {
		s.setKeyless(true)
		return nil, keylessRetry
	}
	rc := s.r.opts.Router.Recheck(s.project.enrollment, s.project.account)
	s.stateID, s.gen = rc.StateID(), rc.Generation()
	if discarded, waited := s.checkProjectWaits(rc); discarded || waited {
		s.setKeyless(waited)
		if waited {
			return nil, keylessRetry
		}
		return nil, idleWait
	}
	for _, e := range deferred {
		s.checkEntry(rc, e)
	}
	after := map[Signal]string{}
	maps.Copy(after, s.scanAfter)
	var entries []entry
	var firstSig Signal
	var firstProj string
	waiting := false
	for scanned := 0; len(entries) < limit && scanned < max(limit*4, maxMergeFiles); scanned++ {
		e, ok := s.nextAfter(after, firstSig)
		if !ok {
			if len(entries) > 0 {
				break
			}
			hadWork := s.scanFound
			wasWait := waiting || s.scanWait
			s.scanAfter = nil
			s.scanFound = false
			s.scanWait = false
			if hadWork {
				return nil, 0
			}
			s.mu.Lock()
			s.keyless = wasWait
			s.blocked = false
			s.mu.Unlock()
			if wasWait {
				return nil, keylessRetry
			}
			return nil, idleWait
		}
		after[e.signal] = e.name
		ready, w := !e.unread, false
		if e.unread {
			ready, w = s.resolveUnread(&e)
			waiting = waiting || w
		}
		if ready && (len(entries) == 0 || e.q.Project == firstProj) {
			if v := s.checkEntry(rc, e); v == SendNow {
				firstSig = cmp.Or(firstSig, e.signal)
				firstProj = cmp.Or(firstProj, e.q.Project)
				entries = append(entries, e)
				s.scanFound = true
				continue
			} else if v == Wait {
				waiting = true
			}
		}
		if len(entries) == 0 {
			s.scanAfter = maps.Clone(after)
		}
	}
	if len(entries) == 0 {
		s.scanAfter = after
		s.scanWait = s.scanWait || waiting
		return nil, 0
	}
	s.setKeyless(false)
	return entries, idleWait
}
func (s *sender) resolveBatchPolicy(c claim.Claim) (Policy, bool) {
	if s.project == nil {
		pol, ok := s.r.resolve(c, s.route.account)
		return pol, ok && s.r.mayLeave(s.route, pol.Key != "")
	}
	return s.r.projectReady(s.project.enrollment, s.project.toolLabel(), s.project.account, true)
}
func (s *sender) postBatch(ctx context.Context, pol Policy, batch []entry, body []byte) (outcome, time.Duration, string, int64) {
	if s.project == nil {
		return s.send(ctx, pol, batch[0], body, nil)
	}
	return s.send(ctx, pol, batch[0], body, func() (outcome, time.Duration, string) {
		if !s.r.laneActive(s.project.account) || !s.r.mayLeaveAccount(s.project.account, pol.Key != "") {
			return keyless, keylessRetry, "lane changed before send"
		}
		rc := s.r.opts.Router.Recheck(s.project.enrollment, s.project.account)
		if discarded, waited := s.checkProjectWaits(rc); discarded {
			return aborted, 0, ""
		} else if waited {
			return keyless, keylessRetry, "project waiting before send"
		}
		var discarded, waited bool
		for _, e := range batch {
			v := s.checkEntry(rc, e)
			discarded = discarded || v == Discard
			waited = waited || v == Wait
		}
		if genChanged := rc.Generation() != s.gen || rc.StateID() != s.stateID; discarded || genChanged {
			if genChanged {
				s.r.invalidateProjectPolicy(s.project.enrollment)
			}
			return aborted, 0, ""
		}
		if waited {
			return keyless, keylessRetry, "entry waiting before send"
		}
		return sent, 0, ""
	})
}

func (r *Relay) dropDeselected() {
	if active := r.account(); r.projects() && active != "" && active != sendas.AccountUnreadable {
		for _, s := range r.allProjectSenders() {
			if s.project.account == active && !r.opts.Router.Selected(s.project.enrollment, s.project.account) {
				s.dropMatching(func(entry) bool { return true }, string(WhyDeselected), "")
			}
		}
	}
}
