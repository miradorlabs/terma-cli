//go:build soak

package history

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime/metrics"
	"sync"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/account/api"
	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/builtin"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/history/backfillmeta"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

type soakCfg struct {
	Name        string
	Home        string
	StateDir    string
	URL         string
	Sources     []string
	TwoProjects bool
	WireBps     int64
	Background  bool
	OfflineWait time.Duration
	Preempt     bool
	Out         string
}

type soakMetrics struct {
	Name           string
	Wall           time.Duration
	FirstDiscover  time.Duration
	FirstSession   time.Duration
	PeakRSSMiB     float64
	GCCPUFrac      float64
	GCCPUOfTotal   float64
	SentSessions   int
	SentRecords    int
	SentBytes      int64
	Failed         int
	ProjectIssues  []string
	Skipped        map[string]int
	SkippedSegs    map[string]int
	Err            string
	Yielded        bool
	YieldNoticeAt  time.Time
	ReturnedAt     time.Time
	DiscoveredFile int
	LedgerBytes    int64
	MaxProgressGap time.Duration
}

func soakEnv(home string) map[string]string {
	return map[string]string{
		"HOME": home, "USERPROFILE": home, "XDG_DATA_HOME": filepath.Join(home, ".local", "share"), "XDG_CONFIG_HOME": filepath.Join(home, ".config"),
		"CLAUDE_CONFIG_DIR": filepath.Join(home, ".claude"), "CODEX_HOME": filepath.Join(home, ".codex"), "COPILOT_HOME": filepath.Join(home, ".copilot"),
		"GROK_HOME": filepath.Join(home, ".grok"), "T3CODE_HOME": filepath.Join(home, "t3"),
		"PI_CODING_AGENT_DIR": "", "PI_CONFIG_DIR": "", "PI_CODING_AGENT_SESSION_DIR": "", "OPENCODE_DB": "",
	}
}

func soakSources(names []string) []agents.HistorySource {
	var out []agents.HistorySource
	for _, s := range builtin.Agents("").With[agents.HistorySource]() {
		for _, n := range names {
			if s.Name() == n {
				out = append(out, s)
			}
		}
	}
	return out
}

func gcFractions() (ofUsed, ofTotal float64) {
	samples := []metrics.Sample{{Name: "/cpu/classes/gc/total:cpu-seconds"}, {Name: "/cpu/classes/total:cpu-seconds"}, {Name: "/cpu/classes/idle:cpu-seconds"}}
	metrics.Read(samples)
	gc, total, idle := samples[0].Value.Float64(), samples[1].Value.Float64(), samples[2].Value.Float64()
	if used := total - idle; used > 0 {
		ofUsed = gc / used
	}
	if total > 0 {
		ofTotal = gc / total
	}
	return ofUsed, ofTotal
}

func TestSoakChild(t *testing.T) {
	raw := os.Getenv("SOAK_CHILD")
	if raw == "" {
		t.Skip("run by TestSoak")
	}
	var cfg soakCfg
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		t.Fatal(err)
	}
	for k, v := range soakEnv(cfg.Home) {
		t.Setenv(k, v)
	}
	m := runSoakChild(cfg)
	b, _ := json.Marshal(m)
	if err := os.WriteFile(cfg.Out, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func runSoakChild(cfg soakCfg) soakMetrics {
	start := time.Now()
	m := soakMetrics{Name: cfg.Name}
	st := singleProjectRoutingState(start, "acc1", "org-a", "project-a", "github.com/org-a/app", true, true)
	if cfg.TwoProjects {
		st = twoOrgState(start, false)
	}
	tr := &Transport{Version: "soak", HTTP: NewHTTPClient(), SignIn: &fakeSignIn{account: "acc1", tokens: []string{"tok"}}, Compress: true}
	rates := RatesFor(cfg.WireBps, cfg.Background)
	tr.SetRates(rates)
	tr.OfflineWait = cfg.OfflineWait
	holdings := &APIHoldingsChecker{
		ClientFor: func(projectID string) (*api.Client, error) {
			return api.New(&config.Config{APIURL: cfg.URL, AuthURL: cfg.URL, APIKey: "sk-" + projectID}, api.Options{Version: "soak", ProjectID: projectID})
		},
		OfflineWait: cfg.OfflineWait,
	}
	st.Profile = "default"
	last := start
	var once sync.Once
	var mu sync.Mutex
	opts := Options{
		ReviewUploads: os.Getenv("SOAK_REVIEW") == "1", UserIDFor: func(routing.Project, string) string { return "person" },
		StateDir: cfg.StateDir, Profile: "default", Account: "acc1", AuthURL: "https://auth.example.com", Version: "soak",
		State: st, Sources: soakSources(cfg.Sources), Filter: confFilter(), Holdings: holdings, Transport: tr,
		EndpointFor:     func(string) string { return cfg.URL },
		ReloadState:     func() (routing.State, error) { return st, nil },
		ConsentFor:      selectedAgents(cfg.Sources...),
		Workers:         rates.Workers,
		OfflineWait:     cfg.OfflineWait,
		Supervised:      cfg.Background,
		DiscoverWorkers: 0,
		Progress: func(ev ProgressEvent) {
			mu.Lock()
			defer mu.Unlock()
			m.MaxProgressGap = max(m.MaxProgressGap, time.Since(last))
			last = time.Now()
			switch ev.Kind {
			case ProgressDiscover:
				if m.FirstDiscover == 0 {
					m.FirstDiscover = time.Since(start)
				}
			case ProgressSessionStart:
				once.Do(func() { m.FirstSession = time.Since(start) })
			}
		},
	}
	ctx, cancel := context.WithCancel(context.Background())
	if opts.ReviewUploads {
		progress := opts.Progress
		tr.Keepalive = NewKeepalive(func(ev RetryWaitEvent) { progress(ProgressEvent{Kind: ProgressRetryWait, RetryWait: &ev}) }, 0)
		opts.Progress = func(ev ProgressEvent) { tr.Keepalive.Mark(); progress(ev) }
		defer tr.Keepalive.Heartbeat(ctx, RetryPhaseDiscover)()
	}
	defer cancel()
	if cfg.Preempt {
		opts.Supervised = true
		opts.AcquireLock = func() (func(), error) {
			release, err := backfillmeta.AcquireBackground(cfg.StateDir, "acc1", "default")
			if errors.Is(err, backfillmeta.ErrYield) {
				return nil, ErrYielded
			}
			return release, err
		}
		var fence func()
		var fenceMu sync.Mutex
		opts.OnStoreOpened = func(f func()) { fenceMu.Lock(); fence = f; fenceMu.Unlock() }
		returned := make(chan struct{})
		defer close(returned)
		go func() {
			tick := time.NewTicker(100 * time.Millisecond)
			defer tick.Stop()
			for {
				select {
				case <-returned:
					return
				case <-tick.C:
				}
				if !backfillmeta.IntentBusy(cfg.StateDir, "acc1", "default") {
					continue
				}
				mu.Lock()
				m.Yielded, m.YieldNoticeAt = true, time.Now()
				mu.Unlock()
				cancel()
				select {
				case <-returned:
				case <-time.After(300 * time.Millisecond):
					fenceMu.Lock()
					if fence != nil {
						fence()
					}
					fenceMu.Unlock()
					os.Exit(76)
				}
				return
			}
		}()
	}
	sum, err := Upload(ctx, opts)
	mu.Lock()
	defer mu.Unlock()
	m.MaxProgressGap = max(m.MaxProgressGap, time.Since(last))
	if path, err := DBPath(cfg.StateDir, "acc1", "default"); err == nil {
		for _, suffix := range []string{"", "-wal", "-shm"} {
			if fi, err := os.Stat(path + suffix); err == nil {
				m.LedgerBytes += fi.Size()
			}
		}
	}
	m.ReturnedAt = time.Now()
	m.Wall = time.Since(start)
	m.PeakRSSMiB = peakRSSMiB()
	m.GCCPUFrac, m.GCCPUOfTotal = gcFractions()
	m.SentSessions, m.SentRecords, m.SentBytes, m.Failed = sum.SentSessions, sum.SentRecords, sum.SentBytes, len(sum.Failed)
	m.Skipped, m.SkippedSegs, m.DiscoveredFile = sum.SkippedSessions, sum.SkippedSegments, sum.DiscoveredFiles
	for _, pi := range sum.ProjectIssues {
		m.ProjectIssues = append(m.ProjectIssues, pi.ProjectID+": "+pi.Reason)
	}
	for _, f := range sum.Failed {
		m.ProjectIssues = append(m.ProjectIssues, "failed "+f.SessionID+": "+f.Reason)
	}
	if err != nil {
		m.Err = err.Error()
	}
	return m
}
