//go:build !windows

package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const (
	chaosWorkers     = 3
	chaosLanes       = 2
	chaosCrowd       = 12
	chaosSettleLimit = 90 * time.Second
	chaosQuietLimit  = 45 * time.Second
	chaosRelayLimit  = 75 * time.Second
	chaosFlushLimit  = 10
)

type chaosFaultRun struct {
	Fault  string  `json:"fault"`
	Start  float64 `json:"start_s"`
	Took   float64 `json:"took_s"`
	Landed bool    `json:"landed"`
}

type chaosViolation struct {
	Check  string   `json:"check"`
	At     float64  `json:"at_s"`
	Detail string   `json:"detail"`
	During []string `json:"during,omitempty"`
}

type chaosRun struct {
	t      *testing.T
	sb     *Sandbox
	seed   int64
	cloud  *chaosCloud
	ledger *chaosLedger
	user   *chaosUser
	began  time.Time

	world       sync.RWMutex
	killHooks   atomic.Bool
	hooksKilled atomic.Int64
	flushesPeak atomic.Int64
	lingerPeak  atomic.Int64
	visitors    int
	crowd       []*chaosWorker
	workers     []*chaosWorker

	mu         sync.Mutex
	freed      *sync.Cond
	busy       map[string]bool
	active     []string
	faults     []chaosFaultRun
	violations []chaosViolation
	signedOut  []chaosSpan
}

type chaosSpan struct{ from, to time.Time }

func TestChaos(t *testing.T) {
	if os.Getenv("TERMA_E2E_CHAOS") != "1" {
		t.Skip("run with make chaos")
	}
	seed := time.Now().UnixNano() % 1_000_000
	if v := os.Getenv("TERMA_E2E_CHAOS_SEED"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			t.Fatalf("TERMA_E2E_CHAOS_SEED: %v", err)
		}
		seed = n
	}
	length := 2 * time.Minute
	if v := os.Getenv("TERMA_E2E_CHAOS_FOR"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil {
			t.Fatalf("TERMA_E2E_CHAOS_FOR: %v", err)
		}
		length = d
	}
	pool, err := pickFaults(os.Getenv("TERMA_E2E_CHAOS_FAULTS"))
	if err != nil {
		t.Fatal(err)
	}
	c := newChaosRun(t, seed)
	t.Logf("chaos seed %d for %v over %d faults", seed, length, len(pool))
	c.storm(pool, length)
	recovered := c.settle()
	c.judge(pool, os.Getenv("TERMA_E2E_CHAOS_FAULTS") != "")
	c.report(length, recovered)
}

func pickFaults(names string) ([]chaosFault, error) {
	if names == "" {
		return chaosFaults, nil
	}
	var pool []chaosFault
	for name := range strings.SplitSeq(names, ",") {
		i := slices.IndexFunc(chaosFaults, func(f chaosFault) bool { return f.name == strings.TrimSpace(name) })
		if i < 0 {
			return nil, fmt.Errorf("no fault named %q", name)
		}
		pool = append(pool, chaosFaults[i])
	}
	return pool, nil
}

func newChaosRun(t *testing.T, seed int64) *chaosRun {
	sb := New(t, Isolated, BeforeSetup(), WithProject(chaosUsers[0].project))
	c := &chaosRun{t: t, sb: sb, seed: seed, cloud: newChaosCloud(sb), ledger: &chaosLedger{expected: map[chaosRecord]chaosAccepted{}},
		busy: map[string]bool{}, began: time.Now()}
	c.freed = sync.NewCond(&c.mu)
	installTerma(t, sb.Terma, filepath.Join(sb.pathDir(), "terma"))
	sb.Terma = filepath.Join(sb.pathDir(), "terma")
	sb.startAccountServer(c.cloud.front)
	sb.terma(sb.Repo, "config", "set", "--otlp-url", sb.account.srv.URL)
	c.signIn(chaosUsers[0])
	sb.logHookRelayOnFailure()
	return c
}

func (c *chaosRun) trySignIn(u *chaosUser) error {
	_, out, err := c.sb.tryGrantSetup(u.id, u.org, func(map[string]any) string { return c.cloud.delegate(u) },
		"--org", u.org, "--project", u.project, "--harness", "claude")
	if err != nil {
		return fmt.Errorf("terma setup for %s: %w: %s", u.name, err, strings.Join(strings.Fields(tail(out, 600)), " "))
	}
	return nil
}

func (c *chaosRun) signIn(u *chaosUser) bool {
	err := c.trySignIn(u)
	if err != nil {
		c.violate("setup_recovers", "%v", err)
	}
	c.user = u
	return err == nil
}

func (c *chaosRun) command(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, c.sb.Terma, args...)
	cmd.Dir, cmd.Env, cmd.WaitDelay = c.sb.Repo, c.sb.termaEnv(), 2*time.Second
	return cmd
}

func (c *chaosRun) flush() {
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	_ = c.command(ctx, "spool", "flush", "--quiet", "--force").Run()
}

func (c *chaosRun) newVisitor(rng *rand.Rand) *chaosWorker {
	c.visitors++
	w := c.newWorker(100 + c.visitors)
	w.rng = rand.New(rand.NewSource(rng.Int63()))
	return w
}

func (c *chaosRun) at() float64 { return float64(time.Since(c.began).Milliseconds()) / 1000 }

func (c *chaosRun) violate(check, format string, args ...any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	v := chaosViolation{check, c.at(), fmt.Sprintf(format, args...), slices.Clone(c.active)}
	c.violations = append(c.violations, v)
}

func (c *chaosRun) storm(pool []chaosFault, length time.Duration) {
	workers := make([]*chaosWorker, chaosWorkers)
	for i := range workers {
		workers[i] = c.newWorker(i)
	}
	if slices.ContainsFunc(pool, func(f chaosFault) bool { return f.name == "hook_burst" }) {
		for i := range chaosCrowd {
			c.crowd = append(c.crowd, c.newWorker(1000+i))
		}
	}
	c.began = time.Now()
	stopLoad, stopHelp := make(chan struct{}), make(chan struct{})
	var load, help, lanes sync.WaitGroup
	for _, w := range workers {
		load.Go(func() { w.loop(stopLoad) })
	}
	help.Go(func() { c.hurryRetries(stopHelp) })
	help.Go(func() { c.watchSignIn(stopHelp) })
	help.Go(func() { c.countFlushes(stopHelp) })
	deck := make(chan int)
	rng := rand.New(rand.NewSource(c.seed))
	deadline := c.began.Add(length)
	go func() {
		defer close(deck)
		for {
			for _, i := range rng.Perm(len(pool)) {
				if time.Now().After(deadline) {
					return
				}
				deck <- i
			}
		}
	}()
	var dealt atomic.Int64
	for range chaosLanes {
		lanes.Go(func() {
			for i := range deck {
				own := rand.New(rand.NewSource(c.seed*10_000 + dealt.Add(1)))
				c.inject(pool[i], own)
				time.Sleep(between(own, 100*time.Millisecond, 900*time.Millisecond))
			}
		})
	}
	lanes.Wait()
	close(stopLoad)
	load.Wait()
	for i, w := range workers {
		w.session(fmt.Sprintf("%s-canary-%d", c.user.name, i), false)
	}
	close(stopHelp)
	help.Wait()
}

func (c *chaosRun) inject(f chaosFault, rng *rand.Rand) {
	c.mu.Lock()
	for slices.ContainsFunc(f.parts, func(p string) bool { return c.busy[p] }) {
		c.freed.Wait()
	}
	for _, p := range f.parts {
		c.busy[p] = true
	}
	c.active = append(c.active, f.name)
	start := c.at()
	c.mu.Unlock()

	landed := f.run(c, rng)

	c.mu.Lock()
	defer c.mu.Unlock()
	for _, p := range f.parts {
		delete(c.busy, p)
	}
	i := slices.Index(c.active, f.name)
	c.active = slices.Delete(c.active, i, i+1)
	c.faults = append(c.faults, chaosFaultRun{f.name, start, c.at() - start, landed})
	c.freed.Broadcast()
}

func (c *chaosRun) hurryRetries(stop <-chan struct{}) {
	for {
		select {
		case <-stop:
			return
		case <-time.After(500 * time.Millisecond):
		}
		if unlock, ok := chaosLock(c.spoolFile("delivery.lock"), 0); ok {
			_ = os.Remove(c.spoolFile("retry.json"))
			_ = os.Remove(c.spoolFile("next-attempt"))
			_ = os.Remove(filepath.Join(c.sb.TermaConfig, "relay", "last-error"))
			unlock()
			c.flush()
		}
	}
}

func (c *chaosRun) countFlushes(stop <-chan struct{}) {
	first := map[int]time.Time{}
	for {
		select {
		case <-stop:
			return
		case <-time.After(500 * time.Millisecond):
		}
		now, seen, lingering := time.Now(), map[int]time.Time{}, 0
		for _, pid := range c.processes("spool flush") {
			seen[pid] = now
			if at, ok := first[pid]; ok {
				seen[pid] = at
			}
			if now.Sub(seen[pid]) > time.Second {
				lingering++
			}
		}
		first = seen
		c.flushesPeak.Store(max(c.flushesPeak.Load(), int64(len(seen))))
		c.lingerPeak.Store(max(c.lingerPeak.Load(), int64(lingering)))
	}
}

func (c *chaosRun) watchSignIn(stop <-chan struct{}) {
	for good := time.Now(); ; {
		select {
		case <-stop:
			return
		case <-time.After(100 * time.Millisecond):
		}
		seen := time.Now()
		if c.signedIn() {
			good = seen
			continue
		}
		c.violate("never_signed_out", "%s's live session was removed from this machine", c.user.name)
		c.world.Lock()
		if !c.signedIn() {
			c.cloud.auth.set("")
			c.signIn(c.user)
		}
		c.mu.Lock()
		c.signedOut = append(c.signedOut, chaosSpan{good, time.Now()})
		c.mu.Unlock()
		c.world.Unlock()
	}
}

func (c *chaosRun) whileSignedOut(at time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.ContainsFunc(c.signedOut, func(s chaosSpan) bool { return !at.Before(s.from) && at.Before(s.to) })
}

func (c *chaosRun) signedIn() bool {
	data, err := os.ReadFile(c.credentialsPath())
	if err != nil {
		return true
	}
	var file map[string]struct {
		Session string `json:"session_id"`
	}
	return json.Unmarshal(data, &file) != nil || file["default"].Session != ""
}

func (c *chaosRun) openRepositories() {
	c.mu.Lock()
	workers := slices.Clone(c.workers)
	c.mu.Unlock()
	for _, w := range workers {
		w.hook(fmt.Sprintf("%s-reopen-%d", c.user.name, w.id), "session-start", "SessionStart", map[string]any{"source": "startup"}, "", "", false)
	}
}

func (c *chaosRun) settle() time.Duration {
	agent := c.newVisitor(rand.New(rand.NewSource(c.seed)))
	for began := time.Now(); !c.sb.waitRelay(time.Second) && time.Since(began) < chaosRelayLimit; {
		agent.hook(c.user.name+"-wake", "session-start", "SessionStart", map[string]any{"source": "startup"}, "", "", false)
	}
	healed := time.Now()
	for time.Since(healed) < chaosSettleLimit {
		c.flush()
		if len(c.delivery().missing) == 0 {
			break
		}
		c.openRepositories()
		time.Sleep(500 * time.Millisecond)
	}
	return time.Since(healed)
}
