package history

import (
	"context"
	"slices"
	"sync"

	"github.com/miradorlabs/terma-cli/internal/agents"
)

const (
	discoverWorkers = 8
	discoverWindow  = 2 * discoverWorkers
)

type segSummary struct {
	target     RouteTarget
	ok         bool
	skipReason string
	records    int
}

type fileScan struct {
	key        string
	companions []agents.HistoryFile
	skip       string
	unreadable string
	segs       []segSummary
	err        error
}

type fileScans struct {
	scan    func(i int) fileScan
	results []chan fileScan
	slots   chan struct{}
	cancel  context.CancelFunc
	wg      sync.WaitGroup
}

func (s *fileScans) get(i int) fileScan {
	if s.results == nil {
		return s.scan(i)
	}
	res := <-s.results[i]
	select {
	case <-s.slots:
	default:
	}
	return res
}

func (s *fileScans) stop() {
	if s.cancel != nil {
		s.cancel()
		s.wg.Wait()
	}
}

func scanHistoryFiles(
	ctx context.Context,
	src agents.HistorySource,
	files []agents.HistoryFile,
	resumableKeys map[string]bool,
	resolver *cwdResolver,
	consented func(global bool) bool,
) *fileScans {
	bySession := indexBySession(files)
	childrenByParent := buildChildrenMap(files)
	s := &fileScans{}
	if len(files) < discoverWorkers {
		s.scan = func(i int) fileScan {
			return scanHistoryFile(ctx, src, files[i], bySession, childrenByParent, resumableKeys, resolver, consented)
		}
		return s
	}
	workCtx, cancel := context.WithCancel(ctx)
	s.cancel = cancel
	s.results = make([]chan fileScan, len(files))
	for i := range s.results {
		s.results[i] = make(chan fileScan, 1)
	}
	s.slots = make(chan struct{}, discoverWindow)
	jobs := make(chan int)
	s.wg.Go(func() {
		defer close(jobs)
		for i := range files {
			select {
			case s.slots <- struct{}{}:
			case <-workCtx.Done():
				for ; i < len(files); i++ {
					s.results[i] <- fileScan{err: workCtx.Err()}
				}
				return
			}
			jobs <- i
		}
	})
	for range discoverWorkers {
		s.wg.Go(func() {
			for i := range jobs {
				if err := workCtx.Err(); err != nil {
					s.results[i] <- fileScan{err: err}
					continue
				}
				s.results[i] <- scanHistoryFile(workCtx, src, files[i], bySession, childrenByParent, resumableKeys, resolver, consented)
			}
		})
	}
	return s
}

func scanHistoryFile(
	ctx context.Context,
	src agents.HistorySource,
	f agents.HistoryFile,
	bySession map[string]agents.HistoryFile,
	childrenByParent map[string][]agents.HistoryFile,
	resumableKeys map[string]bool,
	resolver *cwdResolver,
	consented func(global bool) bool,
) fileScan {
	res := fileScan{key: SessionKey(f.SourceSystem, f.SessionID)}
	companions := collectFamily(f, bySession, childrenByParent)
	if f.Active || slices.ContainsFunc(companions, func(c agents.HistoryFile) bool { return c.Active }) {
		res.skip = SkipActive
		return res
	}
	if f.OutsideSince && !resumableKeys[res.key] {
		res.skip = SkipOutsideSince
		return res
	}
	if unreadable := familyReadError(f, companions); unreadable != "" {
		res.skip, res.unreadable = SkipUnreadable, unreadable
		return res
	}
	res.companions = companions
	res.err = src.ReadHistory(ctx, f, agents.HistoryReadOptions{IncludeSupplemental: false, ScanOnly: true}, func(seg agents.HistorySegment) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		target, ok, skipReason := resolver.resolve(ctx, seg)
		if ok && !consented(target.Project.Policy.Global()) {
			ok, skipReason = false, SkipNotSelected
		}
		if seg.RecordCount > 0 {
			res.segs = append(res.segs, segSummary{target: target, ok: ok, skipReason: skipReason, records: seg.RecordCount})
		}
		return nil
	})
	return res
}
