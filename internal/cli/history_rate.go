package cli

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/history"
)

const minHistoryRateBytesPerSec = 1_000

type rateUnit struct {
	suffix string
	scale  float64
}

func historyRateUnits() []rateUnit {
	return []rateUnit{
		{"gib/s", 1 << 30},
		{"mib/s", 1 << 20},
		{"kib/s", 1 << 10},
		{"gb/s", 1e9},
		{"mb/s", 1e6},
		{"kb/s", 1e3},
		{"b/s", 1},
		{"gbps", 1e9 / 8},
		{"mbps", 1e6 / 8},
		{"kbps", 1e3 / 8},
		{"bps", 1.0 / 8},
	}
}

func parseRateSpec(spec string) (int64, bool, error) {
	s := strings.ToLower(strings.TrimSpace(spec))
	switch s {
	case "":
		return 0, false, fmt.Errorf("empty rate")
	case "unlimited", "0":
		return 0, true, nil
	}
	for _, u := range historyRateUnits() {
		num, ok := strings.CutSuffix(s, u.suffix)
		if !ok {
			continue
		}
		v, err := strconv.ParseFloat(strings.TrimSpace(num), 64)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
			return 0, false, fmt.Errorf("invalid rate %q: want a number with a unit such as 8Mbps, 512Kbps or 1MiB/s", spec)
		}
		if v == 0 {
			return 0, true, nil
		}
		bps := v * u.scale
		if bps < minHistoryRateBytesPerSec {
			return 0, false, fmt.Errorf("rate %q is below the 8Kbps (1000 B/s) minimum", spec)
		}
		if bps > math.MaxInt64/2 {
			return 0, false, fmt.Errorf("rate %q is too large; use unlimited", spec)
		}
		return int64(math.Round(bps)), false, nil
	}
	return 0, false, fmt.Errorf("invalid rate %q: want a number with a unit such as 8Mbps, 512Kbps or 1MiB/s, or unlimited", spec)
}

func resolveHistoryRates(spec string, cfg config.Config, background bool) (history.Rates, error) {
	configured := cfg.HistoryMaxRate
	if background {
		configured = cfg.HistoryBackgroundMaxRate
	}
	chosen := cmp.Or(strings.TrimSpace(spec), strings.TrimSpace(configured))
	if chosen == "" {
		return history.DefaultRates(background), nil
	}
	bps, unlimited, err := parseRateSpec(chosen)
	if err != nil {
		if strings.TrimSpace(spec) == "" {
			return history.Rates{}, fmt.Errorf("history rate limit in the config file: %w", err)
		}
		return history.Rates{}, err
	}
	if unlimited {
		bps = 0
	}
	return history.RatesFor(bps, background), nil
}

func applyHistoryWaits(opts history.Options, transport *history.Transport, holdings *history.APIHoldingsChecker, lane string) {
	transport.OfflineWait, transport.InfiniteOffline, transport.InfiniteThrottle = opts.OfflineWait, opts.InfiniteOffline, opts.InfiniteThrottle
	holdings.OfflineWait, holdings.InfiniteOffline, holdings.InfiniteThrottle = opts.OfflineWait, opts.InfiniteOffline, opts.InfiniteThrottle
	reload, check := opts.ReloadState, opts.CheckSignInLost
	holdings.Recheck = func(ctx context.Context) error {
		if check != nil {
			if err := check(ctx, lane); err != nil {
				return err
			}
		}
		if reload != nil {
			_, err := reload()
			return err
		}
		return nil
	}
}
