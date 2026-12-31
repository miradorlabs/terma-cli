package history

import (
	"context"
	"errors"
	"io/fs"
	"sync"

	"github.com/miradorlabs/terma-cli/internal/agents"
)

type dryRunMeasure struct {
	file       agents.HistoryFile
	key        string
	companions []agents.HistoryFile
	routes     map[string]dryRunRouteEst
	skips      Summary
	err        error
}

type dryRunMeasures struct {
	slots   chan struct{}
	running sync.WaitGroup
	results []*dryRunMeasure
}

func (m *dryRunMeasures) start(measure func() dryRunMeasure) {
	res := &dryRunMeasure{}
	m.results = append(m.results, res)
	m.slots <- struct{}{}
	m.running.Go(func() {
		defer func() { <-m.slots }()
		*res = measure()
	})
}

func (m *dryRunMeasures) finish() []*dryRunMeasure {
	m.running.Wait()
	return m.results
}

func (p *routePlanner) measureDryRun(ctx context.Context, src agents.HistorySource, f agents.HistoryFile, key string, companions []agents.HistoryFile, unknownCwds map[string]bool) dryRunMeasure {
	m := dryRunMeasure{file: f, key: key, companions: companions}
	_, statSkip, err := statSession(ctx, src, f, companions)
	if err != nil {
		m.err = err
		return m
	}
	if statSkip != "" {
		m.skips.addSkippedSession(statSkip, 1)
		return m
	}
	routes, err := measureDryRunSession(ctx, p.opts, src, f, key, p.resolver, unknownCwds, p.existingStates, p.resumableByRoute, &m.skips)
	switch {
	case errors.Is(err, context.Canceled):
		m.err = err
	case errors.Is(err, fs.ErrNotExist):
		m.skips.addSkippedSession(SkipMissingFile, 1)
	case err != nil:
		m.skips.addSkippedSession(SkipUnreadable, 1)
	default:
		m.routes = routes
	}
	return m
}

func (p *routePlanner) planMeasured(src agents.HistorySource, measured []*dryRunMeasure) error {
	for _, m := range measured {
		if m.err != nil {
			p.sum.Interrupted = true
			return m.err
		}
		for reason, n := range m.skips.SkippedSessions {
			p.sum.addSkippedSession(reason, n)
		}
		for reason, n := range m.skips.SkippedSegments {
			p.sum.addSkippedSegment(reason, n)
		}
		for eid, est := range m.routes {
			if p.opts.blockedLegacy[eid] == nil {
				p.addBucketPlan(eid, est.project, m.key, m.file, m.companions, src, est.records, est.bytes)
			}
		}
	}
	return nil
}
