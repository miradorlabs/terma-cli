package grok

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"time"
)

const grokUsageSlack = int64(2 * time.Second)

type grokCounters struct {
	ModelCalls          int64 `json:"modelCalls"`
	InputTokens         int64 `json:"inputTokens"`
	OutputTokens        int64 `json:"outputTokens"`
	CachedReadTokens    int64 `json:"cachedReadTokens"`
	CacheCreationTokens int64 `json:"cacheCreationTokens"`
	ReasoningTokens     int64 `json:"reasoningTokens"`
	TotalTokens         int64 `json:"totalTokens"`
}

type grokModelUsage struct {
	grokCounters
	APIDurationMs *int64 `json:"apiDurationMs"`
	CostUsdTicks  *int64 `json:"costUsdTicks"`
}

type grokTurnUsage struct {
	grokModelUsage
	ModelUsage        map[string]*grokModelUsage `json:"modelUsage"`
	UsageIsIncomplete bool                       `json:"usageIsIncomplete"`
}

type grokUsageTurn struct {
	EndedAt string `json:"endedAt"`
	grokModelUsage
	ModelUsage map[string]*grokModelUsage `json:"modelUsage"`

	at   int64
	used bool
}

type grokTurnStamp struct {
	at       int64
	counters grokCounters
}

type grokUsageIndex struct {
	load    func() ([]grokTurnStamp, []*grokUsageTurn, error)
	loaded  bool
	stamps  []grokTurnStamp
	turns   []*grokUsageTurn
	forkMin int64
}

func newGrokUsageIndex(ctx context.Context, dir *os.Root, forkedAtMs int64) *grokUsageIndex {
	return &grokUsageIndex{forkMin: forkedAtMs * int64(time.Millisecond), load: func() ([]grokTurnStamp, []*grokUsageTurn, error) {
		b, _, err := readGrokFile(dir, grokUsageName, grokUsageMax)
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil, nil
		}
		if err != nil {
			return nil, nil, err
		}
		var file struct {
			Turns []*grokUsageTurn `json:"turns"`
		}
		if json.Unmarshal(b, &file) != nil {
			return nil, nil, nil
		}
		var turns []*grokUsageTurn
		for _, t := range file.Turns {
			if t == nil {
				continue
			}
			if at, ok := parseGrokTime(t.EndedAt); ok {
				t.at = at.UnixNano()
				turns = append(turns, t)
			}
		}
		if len(turns) == 0 {
			return nil, nil, nil
		}
		f, _, err := openGrokFile(dir, grokUpdatesName)
		if err != nil {
			return nil, nil, err
		}
		defer func() { _ = f.Close() }()
		var stamps []grokTurnStamp
		err = eachGrokLine(ctx, f, func(_ int64, raw []byte) (bool, error) {
			if !bytes.Contains(raw, []byte(`"turn_completed"`)) {
				return true, nil
			}
			var l grokLine
			var u grokUpdate
			if json.Unmarshal(raw, &l) != nil || decodeGrokJSON(l.Params.Update, &u) != nil || u.Kind != "turn_completed" || u.Usage == nil {
				return true, nil
			}
			at := l.TimestampUs * 1000
			if at <= 0 {
				at = l.Timestamp * int64(time.Second)
			}
			stamps = append(stamps, grokTurnStamp{at: at, counters: u.Usage.grokCounters})
			return true, nil
		})
		return stamps, turns, err
	}}
}

func near(a, b int64) bool { return a-b <= grokUsageSlack && b-a <= grokUsageSlack }

func (x *grokUsageIndex) fill(at int64, usage *grokTurnUsage) {
	if x == nil || usage == nil || !unpriced(usage) {
		return
	}
	if !x.loaded {
		x.loaded = true
		stamps, turns, err := x.load()
		if err != nil {
			return
		}
		x.stamps, x.turns = stamps, turns
	}
	var match *grokUsageTurn
	for _, t := range x.turns {
		if t.used || !near(t.at, at) || t.at < x.forkMin || t.grokCounters != usage.grokCounters {
			continue
		}
		if match != nil {
			return
		}
		match = t
	}
	if match == nil {
		return
	}
	seen := 0
	for _, s := range x.stamps {
		if near(s.at, match.at) && s.counters == match.grokCounters {
			seen++
		}
	}
	if seen != 1 {
		return
	}
	for m, mu := range usage.ModelUsage {
		src := match.ModelUsage[m]
		if mu == nil || mu.CostUsdTicks != nil || src == nil || src.CostUsdTicks == nil || *src.CostUsdTicks < 0 || src.grokCounters != mu.grokCounters {
			continue
		}
		ticks := *src.CostUsdTicks
		mu.CostUsdTicks = &ticks
	}
	match.used = true
}

func unpriced(u *grokTurnUsage) bool {
	for _, mu := range u.ModelUsage {
		if mu != nil && mu.CostUsdTicks == nil {
			return true
		}
	}
	return false
}
