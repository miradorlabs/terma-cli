package cli

import (
	"testing"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/history"
)

func TestRateSpecParsesSIBitsAndBinaryBytes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		spec      string
		want      int64
		unlimited bool
	}{
		{"8Mbps", 1_000_000, false},
		{"2mbps", 250_000, false},
		{"256Kbps", 32_000, false},
		{"500 Kbps", 62_500, false},
		{"1Gbps", 125_000_000, false},
		{"8000bps", 1_000, false},
		{"1.5Mbps", 187_500, false},
		{"1000B/s", 1_000, false},
		{"64KB/s", 64_000, false},
		{"64KiB/s", 65_536, false},
		{"1MB/s", 1_000_000, false},
		{"1MiB/s", 1 << 20, false},
		{"1GiB/s", 1 << 30, false},
		{"unlimited", 0, true},
		{"UNLIMITED", 0, true},
		{"0", 0, true},
		{"0Mbps", 0, true},
	} {
		got, unlimited, err := parseRateSpec(tc.spec)
		if err != nil || got != tc.want || unlimited != tc.unlimited {
			t.Errorf("parseRateSpec(%q) = %d, %v, %v; want %d, %v", tc.spec, got, unlimited, err, tc.want, tc.unlimited)
		}
	}
	for _, bad := range []string{"", "8", "fast", "8 Mbit", "-1Mbps", "NaNMbps", "4000bps", "1e400Mbps"} {
		if _, _, err := parseRateSpec(bad); err == nil {
			t.Errorf("parseRateSpec(%q) succeeded, want an error", bad)
		}
	}
}

func TestHistoryRatesPreferTheFlagThenConfigThenDefault(t *testing.T) {
	t.Parallel()
	cfg := config.Config{HistoryMaxRate: "4Mbps", HistoryBackgroundMaxRate: "1Mbps"}
	for _, tc := range []struct {
		name       string
		spec       string
		cfg        config.Config
		background bool
		want       history.Rates
	}{
		{"default foreground", "", config.Config{}, false, history.DefaultRates(false)},
		{"default background", "", config.Config{}, true, history.DefaultRates(true)},
		{"config foreground", "", cfg, false, history.RatesFor(500_000, false)},
		{"config background", "", cfg, true, history.RatesFor(125_000, true)},
		{"flag beats config", "16Mbps", cfg, false, history.RatesFor(2_000_000, false)},
		{"flag unlimited", "unlimited", cfg, true, history.RatesFor(0, true)},
	} {
		got, err := resolveHistoryRates(tc.spec, tc.cfg, tc.background)
		if err != nil || got != tc.want {
			t.Errorf("%s: resolveHistoryRates = %+v, %v; want %+v", tc.name, got, err, tc.want)
		}
	}
	if got := history.RatesFor(125_000, true); got.Workers != 1 {
		t.Fatalf("background at 1 Mbps uses %d workers, want 1", got.Workers)
	}
	if _, err := resolveHistoryRates("", config.Config{HistoryMaxRate: "warp"}, false); err == nil {
		t.Fatal("a bad config rate must be an error")
	}
	if _, err := resolveHistoryRates("bogus", cfg, false); err == nil {
		t.Fatal("a bad flag rate must be an error")
	}
}
