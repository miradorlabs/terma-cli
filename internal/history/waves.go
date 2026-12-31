package history

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

const (
	defaultWaveFamilies   = 250
	waveSourceByteSoftCap = 250 << 20
)

type historyFamily struct {
	resume  bool
	srcIdx  int
	src     agents.HistorySource
	files   []agents.HistoryFile
	modTime time.Time
	minID   string
	bytes   int64
}

type waveRouteState struct {
	carry    *routeCarry
	rejected int
	struck   bool
}

func buildFamilies(sources []discoveredSource, resumable map[string]bool) []historyFamily {
	var out []historyFamily
	for i, ds := range sources {
		out = append(out, familiesOf(i, ds.src, ds.files)...)
	}
	for i, fam := range out {
		out[i].resume = slices.ContainsFunc(fam.files, func(f agents.HistoryFile) bool { return resumable[SessionKey(f.SourceSystem, f.SessionID)] })
	}
	slices.SortStableFunc(out, func(a, b historyFamily) int {
		if a.resume != b.resume {
			if a.resume {
				return -1
			}
			return 1
		}
		return cmp.Or(b.modTime.Compare(a.modTime), strings.Compare(a.src.SourceSystem(), b.src.SourceSystem()), strings.Compare(a.minID, b.minID))
	})
	return out
}

func familiesOf(srcIdx int, src agents.HistorySource, files []agents.HistoryFile) []historyFamily {
	parent := make([]int, len(files))
	for i := range parent {
		parent[i] = i
	}
	find := func(i int) int {
		for parent[i] != i {
			parent[i] = parent[parent[i]]
			i = parent[i]
		}
		return i
	}
	union := func(a, b int) {
		if ra, rb := find(a), find(b); ra != rb {
			parent[max(ra, rb)] = min(ra, rb)
		}
	}
	byID := make(map[string]int, len(files))
	for i, f := range files {
		if j, ok := byID[f.SessionID]; ok {
			union(i, j)
		} else {
			byID[f.SessionID] = i
		}
	}
	for i, f := range files {
		if f.ParentSessionID == "" || f.ParentSessionID == f.SessionID {
			continue
		}
		if j, ok := byID[f.ParentSessionID]; ok {
			union(i, j)
		}
	}
	_, dbBacked := src.(agents.HistorySessionStatter)
	slot := map[int]int{}
	var out []historyFamily
	for i, f := range files {
		r := find(i)
		k, ok := slot[r]
		if !ok {
			k = len(out)
			slot[r] = k
			out = append(out, historyFamily{srcIdx: srcIdx, src: src, minID: f.SessionID})
		}
		fam := &out[k]
		fam.files = append(fam.files, f)
		if f.ModTime.After(fam.modTime) {
			fam.modTime = f.ModTime
		}
		if f.SessionID < fam.minID {
			fam.minID = f.SessionID
		}
		if !dbBacked {
			fam.bytes += rawSourceBytes(f)
		}
	}
	return out
}

func rawSourceBytes(f agents.HistoryFile) int64 {
	var n int64
	for _, p := range append([]string{f.Path}, f.ExtraPaths...) {
		if p == "" {
			continue
		}
		if fi, err := os.Lstat(p); err == nil && fi.Mode().IsRegular() {
			n += fi.Size()
		}
	}
	return n
}

func sliceWaves(families []historyFamily, maxFamilies int, maxBytes int64) [][]historyFamily {
	var waves [][]historyFamily
	var cur []historyFamily
	var curBytes int64
	for _, f := range families {
		full := maxFamilies > 0 && len(cur) >= maxFamilies
		heavy := maxBytes > 0 && curBytes+f.bytes > maxBytes
		if len(cur) > 0 && (full || heavy) {
			waves = append(waves, cur)
			cur, curBytes = nil, 0
		}
		cur = append(cur, f)
		curBytes += f.bytes
	}
	if len(cur) > 0 {
		waves = append(waves, cur)
	}
	return waves
}

func waveSources(wave []historyFamily) []discoveredSource {
	var out []discoveredSource
	at := map[int]int{}
	for _, fam := range wave {
		i, ok := at[fam.srcIdx]
		if !ok {
			i = len(out)
			at[fam.srcIdx] = i
			out = append(out, discoveredSource{src: fam.src})
		}
		out[i].files = append(out[i].files, fam.files...)
	}
	return out
}

func (opts *Options) pendingByWave(waves [][]historyFamily, states map[string]RouteState, resumable map[string]bool) []int {
	pending := func(f agents.HistoryFile) bool {
		key := SessionKey(f.SourceSystem, f.SessionID)
		if resumable[key] {
			return true
		}
		if f.OutsideSince {
			return false
		}
		for _, st := range states {
			if opts.settled(&st, key) {
				return false
			}
		}
		return true
	}
	counts := make([]int, len(waves)+1)
	for i, wave := range slices.Backward(waves) {
		counts[i] = counts[i+1]
		for _, family := range wave {
			var index *familyIndex
			if len(family.files) > 1 && slices.ContainsFunc(family.files, activeFile) {
				index = newFamilyIndex(family.files)
			}
			for _, f := range family.files {
				if !f.Active && pending(f) && (index == nil || !slices.ContainsFunc(index.companions(f), activeFile)) {
					counts[i]++
				}
			}
		}
	}
	return counts
}

func runWaves(
	ctx context.Context,
	opts Options,
	resolver *cwdResolver,
	existingStates map[string]RouteState,
	resumableByRoute map[string]map[string]bool,
	resumableKeys map[string]bool,
	labelFor func(routing.Project) string,
	now time.Time,
	activeWindow time.Duration,
	wavePlanned func(remaining int),
	report func(ProgressEvent),
	sum *Summary,
) error {
	sources, err := discoverSources(ctx, opts, now, activeWindow, sum)
	if err != nil {
		return err
	}
	listed := 0
	for _, ds := range sources {
		listed += len(ds.files)
	}
	report(ProgressEvent{Kind: ProgressDiscover, Total: listed, Skips: maps.Clone(sum.SkippedSessions)})
	cache := newScanCache(opts, now)
	completed := false
	defer func() { cache.finish(completed) }()
	routes := map[string]*waveRouteState{}
	orgBlocked := map[string]string{}
	families := buildFamilies(sources, resumableKeys)
	regular, recovery := deferWorktreeRecovery(ctx, opts, families, func(f historyFamily) []agents.HistoryFile { return f.files })
	waves := sliceWaves(regular, defaultWaveFamilies, waveSourceByteSoftCap)
	waves = append(waves, sliceWaves(recovery, defaultWaveFamilies, waveSourceByteSoftCap)...)
	var pending []int
	if opts.Supervised {
		pending = opts.pendingByWave(waves, existingStates, resumableKeys)
		wavePlanned(pending[0])
	}
	for i, wave := range waves {
		p := &routePlanner{
			opts: opts, resolver: resolver, existingStates: existingStates, resumableByRoute: resumableByRoute, resumableKeys: resumableKeys,
			labelFor: labelFor, sum: sum, buckets: map[string]*routeBucket{}, held: map[string]*heldRoute{}, cache: cache,
		}
		for _, ds := range waveSources(wave) {
			cache.loadWave(ctx, ds.files, resumableKeys)
			if err := p.planFiles(ctx, ds.src, ds.files); err != nil {
				return err
			}
		}
		if opts.Supervised {
			remaining := pending[i+1]
			for eid, b := range p.buckets {
				st := existingStates[eid]
				for key := range b.sessions {
					if !opts.settled(&st, key) {
						remaining++
					}
				}
			}
			wavePlanned(remaining)
		}
		eids := slices.Sorted(maps.Keys(p.buckets))
		for _, eid := range eids {
			if err := ctx.Err(); err != nil {
				sum.Interrupted = true
				return err
			}
			b := p.buckets[eid]
			if rs := routes[eid]; rs != nil {
				b.carry, b.rejected, b.struck = rs.carry, rs.rejected, rs.struck
			} else {
				st := existingStates[eid]
				b.rejected = st.failedInARow(opts.CountFailedSince)
			}
			err := runRouteLegacy(ctx, opts, existingStates, b, activeWindow, report, orgBlocked, sum)
			routes[eid] = &waveRouteState{carry: b.carry, rejected: b.rejected, struck: b.struck}
			if err != nil {
				if errors.Is(err, context.Canceled) {
					sum.Interrupted = true
				}
				return err
			}
		}
	}
	completed = true
	appendAgedOutFailures(opts.State.Projects, opts.chosenSources(), existingStates, labelFor, sum)
	return nil
}
