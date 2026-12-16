//go:build soak

package history

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/history/backfillmeta"
)

const (
	soakRSSLimitMiB = 250
	soakGCLimit     = 0.25
)

type soakRun struct {
	m        soakMetrics
	exitCode int
	elapsed  time.Duration
}

type soakHarness struct {
	t      *testing.T
	root   string
	srv    *soakServer
	report map[string]any
}

func soakScale() float64 {
	if v, err := strconv.ParseFloat(os.Getenv("SOAK_SCALE"), 64); err == nil && v > 0 {
		return v
	}
	return 1
}

func soakInt(name string, def int) int {
	if v, err := strconv.Atoi(os.Getenv(name)); err == nil && v > 0 {
		return v
	}
	return def
}

func (h *soakHarness) start(cfg soakCfg) (*exec.Cmd, string) {
	h.t.Helper()
	out := filepath.Join(h.root, "metrics-"+cfg.Name+".json")
	_ = os.Remove(out)
	cfg.Out, cfg.URL = out, h.srv.srv.URL
	raw, _ := json.Marshal(cfg)
	cmd := exec.Command(os.Args[0], "-test.run=^TestSoakChild$", "-test.count=1", "-test.timeout=0")
	cmd.Env = append(os.Environ(), "GOMAXPROCS=2", "GOMEMLIMIT=200MiB", "SOAK_CHILD="+string(raw))
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Start(); err != nil {
		h.t.Fatal(err)
	}
	return cmd, out
}

func (h *soakHarness) finish(cmd *exec.Cmd, out string, began time.Time) soakRun {
	err := cmd.Wait()
	r := soakRun{elapsed: time.Since(began)}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		r.exitCode = exitErr.ExitCode()
	}
	if b, rerr := os.ReadFile(out); rerr == nil {
		_ = json.Unmarshal(b, &r.m)
	}
	return r
}

func (h *soakHarness) run(cfg soakCfg) soakRun {
	h.t.Helper()
	began := time.Now()
	cmd, out := h.start(cfg)
	r := h.finish(cmd, out, began)
	h.record(cfg.Name, r)
	return r
}

func (h *soakHarness) record(name string, r soakRun) {
	m := r.m
	h.t.Logf("SOAK %-22s exit=%d wall=%v child=%v discover@%v firstSession@%v rss=%.1fMiB gc=%.1f%% (of-total %.1f%%) sent=%d recs=%d bytes=%d failed=%d issues=%v err=%q skipped=%v segs=%v",
		name, r.exitCode, r.elapsed.Round(time.Millisecond), m.Wall.Round(time.Millisecond), m.FirstDiscover.Round(time.Millisecond), m.FirstSession.Round(time.Millisecond),
		m.PeakRSSMiB, 100*m.GCCPUFrac, 100*m.GCCPUOfTotal, m.SentSessions, m.SentRecords, m.SentBytes, m.Failed, m.ProjectIssues, m.Err, m.Skipped, m.SkippedSegs)
	h.report[name] = map[string]any{"exit": r.exitCode, "elapsed_ms": r.elapsed.Milliseconds(), "metrics": m}
}

func (h *soakHarness) check(ok bool, format string, args ...any) {
	h.t.Helper()
	msg := fmt.Sprintf(format, args...)
	if ok {
		h.t.Logf("PASS %s", msg)
		return
	}
	h.t.Errorf("FAIL %s", msg)
}

func (h *soakHarness) resources(name string, r soakRun) {
	h.t.Helper()
	h.check(r.m.PeakRSSMiB > 0 && r.m.PeakRSSMiB < soakRSSLimitMiB, "%s peak RSS %.1f MiB < %d MiB", name, r.m.PeakRSSMiB, soakRSSLimitMiB)
	h.check(r.m.GCCPUFrac < soakGCLimit, "%s GC CPU %.1f%% of used CPU < 25%%", name, 100*r.m.GCCPUFrac)
}

func TestSoak(t *testing.T) {
	if os.Getenv("SOAK_CHILD") != "" {
		t.Skip("child")
	}
	root := os.Getenv("SOAK_DIR")
	if root == "" {
		root = t.TempDir()
	}
	h := &soakHarness{t: t, root: root, srv: newSoakServer(), report: map[string]any{}}
	defer h.srv.srv.Close()
	defer func() {
		if p := os.Getenv("SOAK_REPORT"); p != "" {
			b, _ := json.MarshalIndent(h.report, "", "  ")
			_ = os.WriteFile(p, b, 0o644)
		}
	}()
	only := os.Getenv("SOAK_ONLY")
	step := func(name string, fn func()) {
		if only != "" && only != name {
			return
		}
		t.Run(name, func(t *testing.T) {
			prev := h.t
			h.t = t
			defer func() { h.t = prev }()
			fn()
		})
	}
	step("a_b_scale", h.scale)
	step("b_giant", h.giant)
	step("c_rate", h.rate)
	step("d_kill", h.kill)
	step("e_offline", h.offline)
	step("f_preempt", h.preempt)
	step("g_holdings", h.holdings)
}

func (h *soakHarness) scale() {
	s := soakScale()
	n := func(v int) int { return max(1, int(math.Round(float64(v)*s))) }
	home := filepath.Join(h.root, "scale")
	began := time.Now()
	c := soakSmallCorpus(h.t, home, map[string]int{"claude": n(3000), "codex": n(3000), "copilot": n(2000), "opencode": n(1500), "antigravity": n(500)})
	h.t.Logf("corpus scale: %d sessions written in %v", c.sessions, time.Since(began).Round(time.Second))
	h.report["scale_sessions"] = c.sessions
	all := []string{"claude", "codex", "copilot", "opencode", "antigravity"}
	state := filepath.Join(h.root, "scale-state")
	h.srv.reset()
	cold := h.run(soakCfg{Name: "a_cold_all", Home: home, StateDir: state, Sources: all})
	h.check(cold.exitCode == 0 && cold.m.Err == "", "cold upload succeeded (exit %d, err %q)", cold.exitCode, cold.m.Err)
	h.check(cold.m.SentSessions >= c.sessions*95/100, "cold upload sent %d of %d sessions", cold.m.SentSessions, c.sessions)
	h.resources("cold 10k", cold)
	warm := h.run(soakCfg{Name: "a_warm_all", Home: home, StateDir: state, Sources: all})
	h.check(warm.exitCode == 0 && warm.m.SentSessions == 0, "warm restart re-sent nothing (sent %d)", warm.m.SentSessions)
	h.resources("warm 10k", warm)
	scanState := filepath.Join(h.root, "scale-scan-state")
	h.srv.reset()
	h.srv.mu.Lock()
	h.srv.heldAll = true
	h.srv.mu.Unlock()
	coldScan := h.run(soakCfg{Name: "a_cold_scan_cacheable", Home: home, StateDir: scanState, Sources: all[:4]})
	warmScan := h.run(soakCfg{Name: "a_warm_scan_cacheable", Home: home, StateDir: scanState, Sources: all[:4]})
	h.srv.reset()
	h.report["a_scan"] = map[string]any{"cold_ms": coldScan.m.Wall.Milliseconds(), "warm_ms": warmScan.m.Wall.Milliseconds(), "cold_launch_ms": coldScan.elapsed.Milliseconds(), "warm_launch_ms": warmScan.elapsed.Milliseconds()}
	h.check(coldScan.m.SentSessions == 0 && warmScan.m.SentSessions == 0, "scan-only runs uploaded nothing (cold %d, warm %d)", coldScan.m.SentSessions, warmScan.m.SentSessions)
	h.check(warmScan.m.Wall < time.Second, "warm restart scan of %d cacheable sessions took %v in-process (< 1s); cold took %v", c.sessions-n(500), warmScan.m.Wall, coldScan.m.Wall)
	h.t.Logf("warm restart from process launch %v vs cold %v", warmScan.elapsed, coldScan.elapsed)
}

func (h *soakHarness) giant() {
	mb := soakInt("SOAK_GIANT_MB", 120)
	home := filepath.Join(h.root, "giant")
	began := time.Now()
	soakGiantCorpus(h.t, home, mb)
	h.t.Logf("giant corpus (%d MiB copilot/opencode sessions) written in %v", mb, time.Since(began).Round(time.Second))
	h.srv.reset()
	r := h.run(soakCfg{Name: "b_giant", Home: home, StateDir: filepath.Join(h.root, "giant-state"), Sources: []string{"claude", "copilot", "opencode"}})
	h.check(r.exitCode == 0 && r.m.Err == "" && r.m.Failed == 0, "giant upload completed without failures (exit %d, err %q, failed %d)", r.exitCode, r.m.Err, r.m.Failed)
	h.check(r.m.SentSessions == 46, "giant upload sent %d of 46 sessions", r.m.SentSessions)
	h.resources("giant", r)
	for _, src := range []string{"claude", "copilot", "opencode"} {
		h.srv.reset()
		one := h.run(soakCfg{Name: "b_giant_" + src, Home: home, StateDir: filepath.Join(h.root, "giant-state-"+src), Sources: []string{src}})
		h.t.Logf("giant %s alone: rss %.1f MiB, GC %.1f%% of used CPU, wall %v, sent %d", src, one.m.PeakRSSMiB, 100*one.m.GCCPUFrac, one.m.Wall, one.m.SentSessions)
	}
}

func (h *soakHarness) rate() {
	home := filepath.Join(h.root, "rate")
	soakRateCorpus(h.t, home, 12, 200<<10)
	h.srv.reset()
	began := time.Now()
	r := h.run(soakCfg{Name: "c_rate_2mbps", Home: home, StateDir: filepath.Join(h.root, "rate-state"), Sources: []string{"claude"}, TwoProjects: true, WireBps: 250_000})
	tr := h.srv.traffic(began)
	span := tr.Last.Sub(tr.First).Seconds()
	got := float64(tr.WireBytes) / span
	h.t.Logf("2 Mbps run: %d wire bytes in %.1fs = %.0f B/s across projects %v", tr.WireBytes, span, got, tr.ByProject)
	h.report["c_rate_2mbps_bps"] = got
	h.check(r.exitCode == 0 && r.m.SentSessions == 24, "2 Mbps run sent all 24 sessions (sent %d)", r.m.SentSessions)
	h.check(math.Abs(got-250_000)/250_000 <= 0.10, "2 Mbps wire rate %.0f B/s within ±10%% of 250000", got)
	h.check(len(tr.ByProject) == 2, "wire debt shared across %d projects", len(tr.ByProject))

	slowHome := filepath.Join(h.root, "slow")
	soakOneRecordCorpus(h.t, slowHome, 1536<<10)
	h.srv.reset()
	began = time.Now()
	s := h.run(soakCfg{Name: "c_rate_256kbps", Home: slowHome, StateDir: filepath.Join(h.root, "slow-state"), Sources: []string{"claude"}, WireBps: 32_000})
	st := h.srv.traffic(began)
	rate := float64(st.BeforeLast) / st.LastStart.Sub(st.First).Seconds()
	h.t.Logf("256 Kbps run: %d requests, %d wire bytes, longest body %v, sustained %.0f B/s (bytes before the last request ÷ time until it started)", st.Requests, st.WireBytes, st.MaxBodyDur, rate)
	h.report["c_rate_256kbps_max_body_ms"] = st.MaxBodyDur.Milliseconds()
	h.report["c_rate_256kbps_bps"] = rate
	h.check(s.exitCode == 0 && s.m.SentSessions == 2, "256 Kbps run sent both sessions (sent %d, err %q)", s.m.SentSessions, s.m.Err)
	h.check(st.MaxBodyDur <= 21*time.Second, "each body finished within the 20s floor (longest %v)", st.MaxBodyDur)
	h.check(rate <= 32_000*1.10, "an oversized body's full wire debt held back the next request: sustained %.0f B/s ≤ 256 Kbps +10%%", rate)
}

func (h *soakHarness) kill() {
	home := filepath.Join(h.root, "kill")
	soakKillCorpus(h.t, home)
	state := filepath.Join(h.root, "kill-state")
	h.srv.reset()
	cfg := soakCfg{Name: "d_kill_first", Home: home, StateDir: state, Sources: []string{"claude"}, WireBps: 400_000}
	began := time.Now()
	cmd, out := h.start(cfg)
	deadline := time.Now().Add(3 * time.Minute)
	for h.srv.wireSoFar() < 6<<20 && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	killedAt := h.srv.wireSoFar()
	_ = cmd.Process.Kill()
	first := h.finish(cmd, out, began)
	h.t.Logf("SIGKILL after %d wire bytes (exit %d)", killedAt, first.exitCode)
	st, _, err := LoadState(state, "acc1", "default", "enr-project-a", "project-a")
	if err != nil {
		h.t.Fatalf("ledger unreadable after SIGKILL: %v", err)
	}
	inProgress, acked := len(st.InProgress), 0
	for _, rec := range st.InProgress {
		acked += rec.AckedChunks
	}
	doneAtKill := len(st.Done)
	h.t.Logf("after SIGKILL: %d done, %d in progress with %d acked chunks checkpointed", doneAtKill, inProgress, acked)
	resumeAt := time.Now()
	second := h.run(soakCfg{Name: "d_kill_resume", Home: home, StateDir: state, Sources: []string{"claude"}})
	tr := h.srv.traffic(resumeAt)
	st, _, err = LoadState(state, "acc1", "default", "enr-project-a", "project-a")
	if err != nil {
		h.t.Fatal(err)
	}
	h.report["d_kill"] = map[string]any{"done_at_kill": doneAtKill, "in_progress_at_kill": inProgress, "acked_chunks_at_kill": acked, "resume_requests": tr.Requests, "resent_chunks": tr.Duplicates}
	h.check(second.exitCode == 0 && len(st.Done) == 36 && len(st.InProgress) == 0, "resume finished every session (done %d of 36, in progress %d)", len(st.Done), len(st.InProgress))
	h.check(second.m.SentSessions == 36-doneAtKill, "resume sent only the %d unfinished sessions (sent %d)", 36-doneAtKill, second.m.SentSessions)
	h.check(tr.Duplicates <= inProgress, "resume re-sent %d already-acked chunks (≤ 1 per in-progress session = %d)", tr.Duplicates, inProgress)
	h.check(acked > 0, "chunk checkpoints were durable at SIGKILL (%d acked chunks recorded)", acked)
}

func (h *soakHarness) offline() {
	home := filepath.Join(h.root, "offline")
	soakHoldingsCorpus(h.t, home, 20)
	state := filepath.Join(h.root, "offline-state")
	h.srv.reset()
	h.srv.mu.Lock()
	h.srv.otlpPlan = []string{"drop", "drop", "html", "html", "drop"}
	h.srv.holdingPlan = []string{"drop", "html"}
	h.srv.mu.Unlock()
	r := h.run(soakCfg{Name: "e_offline", Home: home, StateDir: state, Sources: []string{"claude"}, OfflineWait: 2 * time.Minute})
	st, _, err := LoadState(state, "acc1", "default", "enr-project-a", "project-a")
	if err != nil {
		h.t.Fatal(err)
	}
	h.check(r.exitCode == 0 && r.m.Err == "" && len(r.m.ProjectIssues) == 0, "offline + captive portal run recovered without issues (err %q, issues %v)", r.m.Err, r.m.ProjectIssues)
	h.check(r.m.SentSessions == 20 && len(st.Done) == 20 && len(st.InProgress) == 0 && len(st.Failed) == 0, "all 20 sessions done with zero strikes (done %d, in progress %d, failed %d)", len(st.Done), len(st.InProgress), len(st.Failed))
}

func (h *soakHarness) preempt() {
	home := filepath.Join(h.root, "preempt")
	soakRateCorpus(h.t, home, 6, 200<<10)
	state := filepath.Join(h.root, "preempt-state")
	if _, err := backfillmeta.UpdateJob(state, "acc1", "default", func(j *backfillmeta.Job, _ bool) error {
		j.DesiredState = backfillmeta.DesiredRunning
		return nil
	}); err != nil {
		h.t.Fatal(err)
	}
	h.srv.reset()
	began := time.Now()
	cmd, out := h.start(soakCfg{Name: "f_preempt_bg", Home: home, StateDir: state, Sources: []string{"claude"}, TwoProjects: true, WireBps: 50_000, Background: true, Preempt: true})
	deadline := time.Now().Add(time.Minute)
	for h.srv.traffic(began).Requests < 2 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	t0 := time.Now()
	release, err := backfillmeta.AcquireForeground(context.Background(), state, "acc1", "default", backfillmeta.DefaultWaits())
	lat := time.Since(t0)
	acquired := time.Now()
	bg := h.finish(cmd, out, began)
	time.Sleep(time.Second)
	after := h.srv.traffic(acquired).Requests
	if release != nil {
		release()
	}
	h.record("f_preempt_bg", bg)
	h.report["f_preempt_latency_ms"] = lat.Milliseconds()
	h.t.Logf("foreground took upload.lock %v after asking (background exit %d, yielded %v)", lat, bg.exitCode, bg.m.Yielded)
	h.check(err == nil, "foreground acquired the lock (err %v)", err)
	h.check(lat < 500*time.Millisecond, "foreground preempted the background worker in %v (< 500 ms)", lat)
	h.check(bg.exitCode == 76 || bg.m.Yielded, "background worker yielded (exit %d)", bg.exitCode)
	h.check(after == 0, "no upload request started after the foreground took the lock (%d)", after)
}

func (h *soakHarness) holdings() {
	home := filepath.Join(h.root, "holdings")
	c := soakHoldingsCorpus(h.t, home, 600)
	held := map[string]bool{}
	for i := range c.sessions {
		if i%3 == 0 {
			held[confID(fmt.Sprintf("h%05d", i), 1)] = true
		}
	}
	for _, legacy := range []bool{false, true} {
		name := "g_holdings_batch"
		if legacy {
			name = "g_holdings_legacy_404"
		}
		h.srv.reset()
		h.srv.mu.Lock()
		h.srv.legacyOnly, h.srv.held = legacy, func(id string) bool { return held[id] }
		h.srv.mu.Unlock()
		r := h.run(soakCfg{Name: name, Home: home, StateDir: filepath.Join(h.root, name+"-state"), Sources: []string{"claude"}})
		tr := h.srv.traffic(time.Time{})
		h.t.Logf("%s: POST %d (404 %d), GET %d, sent %d, already held %d", name, tr.Posts, tr.Post404, tr.Gets, r.m.SentSessions, r.m.Skipped[SkipAlreadyHeld])
		h.report[name+"_calls"] = map[string]int{"posts": tr.Posts, "post_404": tr.Post404, "gets": tr.Gets}
		h.check(r.m.SentSessions == c.sessions-len(held) && r.m.Skipped[SkipAlreadyHeld] == len(held), "%s sent %d and skipped %d held (want %d / %d)", name, r.m.SentSessions, r.m.Skipped[SkipAlreadyHeld], c.sessions-len(held), len(held))
		if legacy {
			h.check(tr.Post404 == 1 && tr.Gets > 0, "%s fell back after one 404 (POST 404 %d, GET %d)", name, tr.Post404, tr.Gets)
		} else {
			h.check(tr.Posts > 0 && tr.Gets == 0, "%s used batch POST only (POST %d, GET %d)", name, tr.Posts, tr.Gets)
		}
	}
}

func TestSoakNativeResults(t *testing.T) {
	for _, agent := range []string{"claude", "codex"} {
		t.Run(agent, func(t *testing.T) {
			root := t.TempDir()
			h := &soakHarness{t: t, root: root, srv: newSoakServer(), report: map[string]any{}}
			defer h.srv.srv.Close()
			e := newSoakEnv(t, filepath.Join(root, "home"))
			id := confID("result", 1)
			const size = (64 << 20) - 4096
			const ts = "2026-10-01T00:00:00Z"
			path := claudeConfPath(e, "result", id) + ".jsonl"
			if agent == "codex" {
				path = filepath.Join(e.home, ".codex", "sessions", "2026", "10", "01", "rollout-2026-10-01T00-00-00-"+id+".jsonl")
			}
			e.write(path, "")
			file, err := os.OpenFile(path, os.O_WRONLY, 0600)
			if err != nil {
				t.Fatal(err)
			}
			if agent == "codex" {
				fmt.Fprintf(file, `{"type":"session_meta","timestamp":%q,"payload":{"id":%q,"cwd":%q}}`+"\n", ts, id, e.repoA)
			}
			for i := range 10 {
				name := fmt.Sprint(i)
				if agent == "codex" {
					fmt.Fprintf(file, `{"type":"response_item","timestamp":%q,"payload":{"type":"function_call","call_id":%q,"name":"exec_command","arguments":"{}"}}`+"\n", ts, name)
					fmt.Fprintf(file, `{"type":"response_item","timestamp":%q,"payload":{"type":"function_call_output","call_id":%q,"output":"`, ts, name)
				} else {
					fmt.Fprint(file, confLines(claudeConfAssistant(id, e.repoA, ts, name, "tool_use", 1, claudeConfToolUse(name, "qa"))))
					fmt.Fprintf(file, `{"type":"user","sessionId":%q,"timestamp":%q,"cwd":%q,"message":{"content":[{"type":"tool_result","tool_use_id":%q,"content":"`, id, ts, e.repoA, name)
				}
				block := strings.Repeat(`\n`, 2048)
				n := 512
				if i >= 8 {
					block = strings.Repeat("a", 4096)
					n = size / len(block)
				}
				for range n {
					if _, err := file.WriteString(block); err != nil {
						t.Fatal(err)
					}
				}
				if agent == "codex" {
					fmt.Fprintln(file, `"}}`)
				} else {
					fmt.Fprintln(file, `"}]}}`)
				}
			}
			if err := file.Close(); err != nil {
				t.Fatal(err)
			}
			old := e.now.Add(-24 * time.Hour)
			if err := os.Chtimes(path, old, old); err != nil {
				t.Fatal(err)
			}
			r := h.run(soakCfg{Name: "results-" + agent, Home: e.home, StateDir: e.stateDir, Sources: []string{agent}, Background: true})
			h.resources(agent, r)
			if r.exitCode != 0 || r.m.Err != "" || r.m.Failed != 0 || r.m.SentSessions != 1 || r.m.SentBytes < 14<<20 {
				t.Fatal("large results did not reach the test receiver")
			}
		})
		if t.Failed() {
			return
		}
	}
}
