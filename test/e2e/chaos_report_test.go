//go:build !windows

package e2e

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

type chaosReport struct {
	Seed           int64            `json:"seed"`
	For            string           `json:"for"`
	Pool           string           `json:"only_faults,omitempty"`
	Terma          string           `json:"terma"`
	Passed         bool             `json:"passed"`
	Hooks          int              `json:"hooks"`
	HooksKilled    int64            `json:"hooks_killed"`
	HookP99        int64            `json:"hook_p99_ms"`
	HookSlowest    int64            `json:"hook_slowest_ms"`
	FlushesPeak    int64            `json:"flushes_at_once"`
	LingerPeak     int64            `json:"lingering_flushes_at_once"`
	Commits        int              `json:"commits"`
	StampsDue      int              `json:"commit_stamps_due"`
	Stamped        int              `json:"commit_stamps"`
	Expected       int              `json:"records_expected"`
	Missing        int              `json:"records_missing"`
	SignedOut      int              `json:"records_lost_signed_out"`
	Duplicated     int              `json:"records_duplicated"`
	Declared       map[string]int   `json:"losses_declared"`
	Relay          map[string]int   `json:"relay_counters"`
	ExportsGivenUp int              `json:"exports_given_up"`
	RecoveredIn    float64          `json:"recovered_s"`
	Violations     []chaosViolation `json:"violations"`
	Faults         []chaosFaultRun  `json:"faults"`
}

func (c *chaosRun) judge(pool []chaosFault, required bool) {
	d := c.delivery()
	kinds := map[string][]string{}
	hooks := 0
	for _, r := range d.missing {
		what := r.session
		if r.key != "" {
			what += " " + r.key
		}
		accepted := c.ledger.expected[r]
		what = fmt.Sprintf("%s at %.1fs", what, accepted.at.Sub(c.began).Seconds())
		if accepted.said != "" {
			what += fmt.Sprintf(" (the hook said %q)", tail(accepted.said, 200))
		}
		kinds[r.kind] = append(kinds[r.kind], what)
		if r.kind != chaosRelayRecord && r.kind != chaosRelaySpan {
			hooks++
		}
	}
	declared := 0
	for _, n := range c.declaredLosses() {
		declared += n
	}
	for _, kind := range slices.Sorted(maps.Keys(kinds)) {
		if kind != chaosRelayRecord && kind != chaosRelaySpan && hooks <= declared {
			continue
		}
		c.violate("no_silent_loss", "%d %s never arrived, %d losses declared: %s", len(kinds[kind]), kind, declared, strings.Join(kinds[kind][:min(8, len(kinds[kind]))], ", "))
	}
	if missed := c.ledger.unstamped; len(missed) > 0 {
		c.violate("commits_stamped", "%d of %d commits of an agent's edit carry no trailer for its session: %s", len(missed), c.ledger.stampDue, strings.Join(missed[:min(8, len(missed))], ", "))
	}
	if len(d.misrouted) > 0 {
		c.violate("accounts_stay_apart", "%d records: %s", len(d.misrouted), strings.Join(d.misrouted[:min(5, len(d.misrouted))], "; "))
	}
	if n := c.cloud.reusedTokens(); n > 0 {
		c.violate("no_token_reuse", "%d refresh tokens were presented again after their replacement was used", n)
	}
	if !c.sb.waitRelay(5 * time.Second) {
		c.violate("relay_comes_back", "no relay answers on %s after the faults ended", c.sb.relayAddr)
	}
	quiet := waitFor(chaosQuietLimit, func() bool { return len(c.processes("spool")) == 0 && len(c.processes("relay run")) <= 1 })
	if !quiet {
		c.violate("no_leftover_processes", "%d flushes and %d relays still run", len(c.processes("spool")), len(c.processes("relay run")))
	}
	if n := c.lingerPeak.Load(); n > chaosFlushLimit {
		c.violate("flushes_stay_few", "%d flushes over a second old ran at once, more than %d", n, chaosFlushLimit)
	}
	for i := range chaosWorkers {
		if out := strings.TrimSpace(c.sb.gitIn(filepath.Join(c.sb.Dir, fmt.Sprintf("worker-%d", i)), "status", "--porcelain", "--untracked-files=all", "--", ".", ":!src")); out != "" {
			c.violate("repositories_untouched", "worker %d: %s", i, out)
		}
	}
	for _, f := range pool {
		if !slices.ContainsFunc(c.faults, func(r chaosFaultRun) bool { return r.Fault == f.name && r.Landed }) && required {
			c.violate("faults_land", "%s never took effect", f.name)
		}
	}
}

func (c *chaosRun) report(length, recovered time.Duration) {
	d := c.delivery()
	hooks, p99, slowest := c.ledger.hookTimes()
	relay, _ := c.sb.relayStatsLive()
	r := chaosReport{Seed: c.seed, For: length.String(), Pool: os.Getenv("TERMA_E2E_CHAOS_FAULTS"), Terma: Version(c.sb.Terma), Passed: len(c.violations) == 0,
		Hooks: hooks, HooksKilled: c.hooksKilled.Load(), HookP99: p99.Milliseconds(), HookSlowest: slowest.Milliseconds(), FlushesPeak: c.flushesPeak.Load(), LingerPeak: c.lingerPeak.Load(),
		Commits: c.ledger.commits, StampsDue: c.ledger.stampDue, Stamped: c.ledger.stampDue - len(c.ledger.unstamped), Expected: d.expected, Missing: len(d.missing), SignedOut: d.signedOut, Duplicated: d.duplicated,
		Declared: c.declaredLosses(), Relay: relay, ExportsGivenUp: c.ledger.gaveUp, RecoveredIn: recovered.Seconds(), Violations: c.violations, Faults: c.faults}
	dir := os.Getenv("TERMA_E2E_REPORT")
	if dir == "" {
		dir = "report"
	}
	raw, _ := json.MarshalIndent(r, "", "  ")
	text := r.markdown()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		c.t.Error(err)
	}
	for name, data := range map[string][]byte{"chaos.json": append(raw, '\n'), "chaos.md": []byte(text)} {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
			c.t.Error(err)
		}
	}
	c.t.Log("\n" + text)
	if !r.Passed {
		c.t.Errorf("chaos seed %d broke %d checks; replay with: %s", c.seed, len(r.Violations), r.replay())
	}
}

func (r chaosReport) replay() string {
	if r.Pool != "" {
		return fmt.Sprintf("make chaos SEED=%d FOR=%s FAULTS=%s", r.Seed, r.For, r.Pool)
	}
	return fmt.Sprintf("make chaos SEED=%d FOR=%s", r.Seed, r.For)
}

func (r chaosReport) markdown() string {
	var b strings.Builder
	verdict := "passed"
	if !r.Passed {
		verdict = "FAILED"
	}
	fmt.Fprintf(&b, "# CLI chaos: %s\n\n%s, seed %d for %s. Replay with `%s`.\n\n", verdict, r.Terma, r.Seed, r.For, r.replay())
	for _, v := range r.Violations {
		fmt.Fprintf(&b, "- **%s** at %.1fs: %s", v.Check, v.At, v.Detail)
		if len(v.During) > 0 {
			fmt.Fprintf(&b, " (during %s)", strings.Join(v.During, ", "))
		}
		b.WriteString("\n")
	}
	fmt.Fprintf(&b, "\n| measure | value |\n|---|---|\n")
	fmt.Fprintf(&b, "| hooks run | %d, and %d killed |\n| hook time, p99 / slowest | %d ms / %d ms |\n| most flushes at once / over a second old | %d / %d |\n", r.Hooks, r.HooksKilled, r.HookP99, r.HookSlowest, r.FlushesPeak, r.LingerPeak)
	fmt.Fprintf(&b, "| commits | %d; %d of %d due a trailer have one |\n", r.Commits, r.Stamped, r.StampsDue)
	fmt.Fprintf(&b, "| records accepted / missing / repeated | %d / %d / %d |\n", r.Expected, r.Missing, r.Duplicated)
	fmt.Fprintf(&b, "| records lost while signed out | %d |\n", r.SignedOut)
	fmt.Fprintf(&b, "| losses terma declared | %v |\n| exports no relay took | %d |\n| caught up after | %.1fs |\n\n", r.Declared, r.ExportsGivenUp, r.RecoveredIn)
	if r.Missing > 0 {
		fmt.Fprintf(&b, "The relay running at the end counted %v.\n\n", r.Relay)
	}
	runs, landed := map[string]int{}, map[string]int{}
	for _, f := range r.Faults {
		runs[f.Fault]++
		if f.Landed {
			landed[f.Fault]++
		}
	}
	b.WriteString("| fault | injected | took effect |\n|---|---|---|\n")
	for _, name := range slices.Sorted(maps.Keys(runs)) {
		fmt.Fprintf(&b, "| %s | %d | %d |\n", name, runs[name], landed[name])
	}
	return b.String()
}
