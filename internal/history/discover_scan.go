package history

import (
	"context"
	"slices"
	"sync"

	"github.com/miradorlabs/terma-cli/internal/agents"
)

const discoverWorkers = 8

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

func scanHistoryFiles(
	ctx context.Context,
	src agents.HistorySource,
	files []agents.HistoryFile,
	resumableKeys map[string]bool,
	resolver *cwdResolver,
	consented func(global bool) bool,
) func(i int) fileScan {
	bySession := indexBySession(files)
	childrenByParent := buildChildrenMap(files)
	scan := func(i int) fileScan {
		return scanHistoryFile(ctx, src, files[i], bySession, childrenByParent, resumableKeys, resolver, consented)
	}
	if len(files) < discoverWorkers {
		return scan
	}
	out := make([]fileScan, len(files))
	jobs := make(chan int, len(files))
	for i := range files {
		jobs <- i
	}
	close(jobs)
	var wg sync.WaitGroup
	for range discoverWorkers {
		wg.Go(func() {
			for i := range jobs {
				if err := ctx.Err(); err != nil {
					out[i].err = err
					continue
				}
				out[i] = scan(i)
			}
		})
	}
	wg.Wait()
	return func(i int) fileScan { return out[i] }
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
	res.companions = collectFamily(f, bySession, childrenByParent)
	if f.Active || slices.ContainsFunc(res.companions, func(c agents.HistoryFile) bool { return c.Active }) {
		res.skip = SkipActive
		return res
	}
	if f.OutsideSince && !resumableKeys[res.key] {
		res.skip = SkipOutsideSince
		return res
	}
	if unreadable := familyReadError(f, res.companions); unreadable != "" {
		res.skip, res.unreadable = SkipUnreadable, unreadable
		return res
	}
	res.err = src.ReadHistory(ctx, f, agents.HistoryReadOptions{IncludeSupplemental: false}, func(seg agents.HistorySegment) error {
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
