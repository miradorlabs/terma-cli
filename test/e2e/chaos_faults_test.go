//go:build !windows

package e2e

import (
	"context"
	"encoding/json"
	"math/rand"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type chaosFault struct {
	name  string
	parts []string
	run   func(c *chaosRun, rng *rand.Rand) bool
}

const (
	partIngest = "ingest"
	partSignIn = "sign-in"
	partRelay  = "relay"
	partSpool  = "spool"
	partHooks  = "hooks"
	partBinary = "binary"
	partAPI    = "api"
)

var chaosFaults = []chaosFault{
	{"ingest_down", []string{partIngest}, breakIngest("down")},
	{"ingest_throttled", []string{partIngest}, breakIngest("throttled")},
	{"ingest_reset", []string{partIngest}, breakIngest("reset")},
	{"ingest_ack_lost", []string{partIngest}, breakIngest("ack_lost")},
	{"ingest_slow", []string{partIngest}, breakIngest("slow")},
	{"ingest_unavailable", []string{partIngest}, breakIngest("unavailable")},
	{"ingest_stored_unavailable", []string{partIngest}, breakIngest("stored_unavailable")},
	{"ingest_stall", []string{partIngest}, breakIngest("stall")},
	{"ingest_bad_gateway", []string{partIngest}, breakIngest("bad_gateway")},
	{"ingest_block_page", []string{partIngest}, breakIngest("block_page")},
	{"ingest_login_redirect", []string{partIngest}, breakIngest("login_redirect")},
	{"ingest_refusal_page", []string{partIngest}, refuseWithPage},
	{"auth_down", []string{partSignIn}, breakAuth("down")},
	{"auth_throttled", []string{partSignIn}, breakAuth("throttled")},
	{"auth_reset", []string{partSignIn}, breakAuth("reset")},
	{"auth_ack_lost", []string{partSignIn}, breakAuth("ack_lost")},
	{"auth_slow", []string{partSignIn}, breakAuth("slow")},
	{"auth_truncated", []string{partSignIn}, breakAuth("truncated")},
	{"auth_superseded", []string{partSignIn}, breakAuth("superseded")},
	{"auth_bad_gateway", []string{partSignIn}, breakAuth("bad_gateway")},
	{"auth_block_page", []string{partSignIn}, breakAuth("block_page")},
	{"auth_empty_ok", []string{partSignIn}, breakAuth("empty_ok")},
	{"auth_rotation_down", []string{partSignIn}, failRefreshAfterRevoke},
	{"platform_cache_flush", []string{partSignIn, partIngest}, flushPlatformCache},
	{"policy_degraded", []string{partAPI, partSignIn, partRelay}, degradePolicy},
	{"setup_during_outage", []string{partAPI, partSignIn, partRelay, partSpool, partHooks, partBinary}, setUpDuringOutage},
	{"access_token_revoked", []string{partSignIn}, revokeAccessToken},
	{"sleep_mid_refresh", []string{partSignIn, partRelay, partSpool}, sleepMidRefresh},
	{"account_switch", []string{partSignIn, partRelay, partSpool, partIngest, partHooks, partBinary, partAPI}, switchAccounts},
	{"relay_sigkill", []string{partRelay}, signalRelay(syscall.SIGKILL)},
	{"relay_sigterm", []string{partRelay}, signalRelay(syscall.SIGTERM)},
	{"relay_freeze", []string{partRelay}, freezeRelay},
	{"relay_port_taken", []string{partRelay}, takeRelayPort},
	{"relay_handoff", []string{partRelay, partBinary}, handOffRelay},
	{"relay_record_truncated", []string{partRelay}, truncateRelayRecord},
	{"binary_replaced", []string{partBinary}, replaceBinary},
	{"hook_sigkill", []string{partHooks}, killHooks},
	{"hook_burst", []string{partHooks}, burstHooks},
	{"flush_sigkill", []string{partSpool}, interruptFlush(syscall.SIGKILL)},
	{"flush_freeze", []string{partSpool}, interruptFlush(syscall.SIGSTOP)},
	{"spool_locked", []string{partSpool}, lockSpool},
	{"spool_unwritable", []string{partSpool}, denySpool},
	{"spool_torn_write", []string{partSpool}, tearSpool},
	{"state_truncated", []string{partSpool, partRelay}, truncateState},
}

func between(rng *rand.Rand, low, high time.Duration) time.Duration {
	return low + time.Duration(rng.Int63n(int64(high-low)))
}

func breakIngest(mode string) func(*chaosRun, *rand.Rand) bool {
	return func(c *chaosRun, rng *rand.Rand) bool {
		c.cloud.ingest.set(mode)
		defer c.cloud.ingest.set("")
		return c.holdUntilHit(&c.cloud.ingest, between(rng, time.Second, 3*time.Second))
	}
}

func refuseWithPage(c *chaosRun, rng *rand.Rand) bool {
	codes := []string{"400", "403", "405", "451"}
	return breakIngest("refusal_page_"+codes[rng.Intn(len(codes))])(c, rng)
}

func breakAuth(mode string) func(*chaosRun, *rand.Rand) bool {
	return func(c *chaosRun, rng *rand.Rand) bool {
		c.expireAccessToken()
		c.cloud.auth.set(mode)
		defer c.cloud.auth.set("")
		return c.holdUntilHit(&c.cloud.auth, between(rng, time.Second, 4*time.Second))
	}
}

func (c *chaosRun) holdUntilHit(e *chaosEdge, hold time.Duration) bool {
	began := time.Now()
	for time.Since(began) < hold || e.landed() == 0 && time.Since(began) < hold+5*time.Second {
		time.Sleep(100 * time.Millisecond)
	}
	return e.landed() > 0
}

func revokeAccessToken(c *chaosRun, _ *rand.Rand) bool {
	c.cloud.revokeAccessTokens()
	return true
}

func sleepMidRefresh(c *chaosRun, rng *rand.Rand) bool {
	mode := "hang_unprocessed"
	if rng.Intn(2) == 0 {
		mode = "hang_processed"
	}
	c.expireAccessToken()
	c.cloud.auth.set(mode)
	go c.flush()
	asleep := waitFor(8*time.Second, func() bool { return c.cloud.auth.landed() > 0 })
	for _, pid := range append(c.processes("spool flush"), c.processes("relay run")...) {
		_ = killProcess(pid)
	}
	c.editCredentials(func(cred map[string]any) {
		raw, _ := cred["refresh_in_doubt_since"].(string)
		if at, err := time.Parse(time.RFC3339Nano, raw); err == nil {
			cred["refresh_in_doubt_since"] = at.Add(-10 * time.Minute).Format(time.RFC3339Nano)
		}
	})
	c.cloud.auth.set("")
	return asleep
}

func switchAccounts(c *chaosRun, rng *rand.Rand) bool {
	c.world.Lock()
	defer c.world.Unlock()
	home := c.user
	c.cloud.ingest.set("down")
	backlog := c.newVisitor(rng)
	backlog.session(home.name+"-backlog-"+strconv.Itoa(int(rng.Int31())), false)
	away := chaosUsers[(slices.Index(chaosUsers, home)+1)%len(chaosUsers)]
	switched := c.signIn(away)
	c.cloud.ingest.set("")
	if switched {
		backlog.session(away.name+"-visit-"+strconv.Itoa(int(rng.Int31())), false)
		c.flush()
	}
	return c.signIn(home) && switched
}

func signalRelay(sig syscall.Signal) func(*chaosRun, *rand.Rand) bool {
	return func(c *chaosRun, rng *rand.Rand) bool {
		pid := c.sb.relayPID()
		landed := pid > 0 && syscall.Kill(pid, sig) == nil
		time.Sleep(between(rng, 100*time.Millisecond, time.Second))
		return landed
	}
}

func freezeRelay(c *chaosRun, rng *rand.Rand) bool {
	pid := c.sb.relayPID()
	if pid <= 0 || syscall.Kill(pid, syscall.SIGSTOP) != nil {
		return false
	}
	time.Sleep(between(rng, time.Second, 5*time.Second))
	return syscall.Kill(pid, syscall.SIGCONT) == nil
}

func takeRelayPort(c *chaosRun, rng *rand.Rand) bool {
	var ln net.Listener
	for deadline := time.Now().Add(3 * time.Second); ln == nil && time.Now().Before(deadline); {
		for _, pid := range c.processes("relay run") {
			_ = killProcess(pid)
		}
		for range 20 {
			if ln, _ = net.Listen("tcp", c.sb.relayAddr); ln != nil {
				break
			}
			time.Sleep(time.Millisecond)
		}
	}
	if ln == nil {
		return false
	}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			_ = conn.Close()
		}
	}()
	time.Sleep(between(rng, time.Second, 3*time.Second))
	return ln.Close() == nil
}

func handOffRelay(c *chaosRun, rng *rand.Rand) bool {
	pid := c.sb.relayPID()
	if pid <= 0 {
		return false
	}
	i := slices.IndexFunc(relayDisruptions, func(d relayDisruption) bool { return d.name == "replaced" })
	relayDisruptions[i].stop(c.t, c.sb, pid)
	time.Sleep(between(rng, time.Second, 3*time.Second))
	return true
}

func replaceBinary(c *chaosRun, _ *rand.Rand) bool {
	data, err := os.ReadFile(c.sb.Terma)
	return err == nil && replaceExecutable(c.sb.Terma, data) == nil
}

func killHooks(c *chaosRun, rng *rand.Rand) bool {
	before := c.hooksKilled.Load()
	c.killHooks.Store(true)
	time.Sleep(between(rng, time.Second, 3*time.Second))
	c.killHooks.Store(false)
	return c.hooksKilled.Load() > before
}

func interruptFlush(sig syscall.Signal) func(*chaosRun, *rand.Rand) bool {
	return func(c *chaosRun, rng *rand.Rand) bool {
		for range 5 {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			cmd := c.command(ctx, "spool", "flush", "--quiet", "--force")
			if cmd.Start() != nil {
				cancel()
				return false
			}
			done := make(chan struct{})
			go func() { _ = cmd.Wait(); close(done) }()
			select {
			case <-done:
				cancel()
				continue
			case <-time.After(between(rng, 5*time.Millisecond, 60*time.Millisecond)):
			}
			landed := cmd.Process.Signal(sig) == nil
			if sig == syscall.SIGSTOP {
				time.Sleep(between(rng, 500*time.Millisecond, 3*time.Second))
				_ = cmd.Process.Signal(syscall.SIGCONT)
			}
			<-done
			cancel()
			if landed {
				return true
			}
		}
		return false
	}
}

func (c *chaosRun) spoolFile(name string) string {
	return filepath.Join(c.sb.TermaConfig, "spool", name)
}

func lockSpool(c *chaosRun, rng *rand.Rand) bool {
	unlock, ok := chaosLock(c.spoolFile("flush.lock"), 2*time.Second)
	if !ok {
		return false
	}
	defer unlock()
	time.Sleep(between(rng, 500*time.Millisecond, 2*time.Second))
	return true
}

func denySpool(c *chaosRun, rng *rand.Rand) bool {
	if os.Geteuid() == 0 {
		return false
	}
	dir, events := c.spoolFile(""), c.spoolFile("events.jsonl")
	_ = os.Chmod(events, 0o400)
	denied := os.Chmod(dir, 0o500) == nil
	time.Sleep(between(rng, 500*time.Millisecond, 2*time.Second))
	_ = os.Chmod(dir, 0o700)
	_ = os.Chmod(events, 0o600)
	return denied
}

func tearSpool(c *chaosRun, _ *rand.Rand) bool {
	unlock, ok := chaosLock(c.spoolFile("flush.lock"), 2*time.Second)
	if !ok {
		return false
	}
	defer unlock()
	f, err := os.OpenFile(c.spoolFile("events.jsonl"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return false
	}
	defer f.Close()
	_, err = f.WriteString(`{"time":"2026-12-23T00:00:00Z","name":"terma.sess`)
	return err == nil
}

func truncateState(c *chaosRun, rng *rand.Rand) bool {
	files := []string{"spool/retry.json", "spool/next-attempt", "spool/last-flush", "relay/stats.json"}
	landed := false
	for _, i := range rng.Perm(len(files))[:2] {
		landed = os.WriteFile(filepath.Join(c.sb.TermaConfig, files[i]), nil, 0o600) == nil || landed
	}
	return landed
}

func truncateRelayRecord(c *chaosRun, rng *rand.Rand) bool {
	pid := c.sb.relayPID()
	landed := pid > 0 && os.WriteFile(filepath.Join(c.sb.TermaConfig, "relay", "daemon.json"), nil, 0o600) == nil
	time.Sleep(between(rng, time.Second, 3*time.Second))
	return landed
}

func chaosLock(path string, wait time.Duration) (func(), bool) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, false
	}
	for deadline := time.Now().Add(wait); ; time.Sleep(time.Millisecond) {
		if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil {
			return func() { _ = f.Close() }, true
		}
		if time.Now().After(deadline) {
			_ = f.Close()
			return nil, false
		}
	}
}

func (c *chaosRun) credentialsPath() string {
	return filepath.Join(c.sb.TermaConfig, "user-credentials.json")
}

func (c *chaosRun) editCredentials(edit func(cred map[string]any)) {
	unlock, ok := chaosLock(c.credentialsPath()+".lock", 2*time.Second)
	if !ok {
		return
	}
	defer unlock()
	data, err := os.ReadFile(c.credentialsPath())
	if err != nil {
		return
	}
	var file map[string]map[string]any
	if json.Unmarshal(data, &file) != nil || file["default"] == nil {
		return
	}
	edit(file["default"])
	data, _ = json.Marshal(file)
	next := c.credentialsPath() + ".chaos"
	if os.WriteFile(next, data, 0o600) == nil {
		_ = os.Rename(next, c.credentialsPath())
	}
}

func (c *chaosRun) expireAccessToken() {
	c.editCredentials(func(cred map[string]any) {
		if cred["refresh_token"] != nil {
			cred["expires_at"] = time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)
		}
	})
}

func (c *chaosRun) processes(args string) []int {
	out, _ := exec.Command("ps", "-axo", "pid=,args=").Output()
	var pids []int
	for line := range strings.Lines(string(out)) {
		pid, command, _ := strings.Cut(strings.TrimSpace(line), " ")
		if n, err := strconv.Atoi(pid); err == nil && strings.HasPrefix(strings.TrimSpace(command), c.sb.Terma+" "+args) {
			pids = append(pids, n)
		}
	}
	return pids
}
