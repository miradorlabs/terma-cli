package selfupdate

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/semconv"
)

type upgrades struct {
	b         brewed
	t         *testing.T
	asked     []UpgradeRequest
	answers   []any
	removeOld bool
}

func (u *upgrades) upgrade(ctx context.Context, m Manager, r UpgradeRequest) (string, error) {
	u.asked = append(u.asked, r)
	if m.Name != "Homebrew" || m.Terma != u.b.link {
		u.t.Fatalf("upgraded through %+v", m)
	}
	if len(u.answers) == 0 {
		u.t.Fatalf("upgraded %d times, more than answered", len(u.asked))
	}
	answer := u.answers[0]
	u.answers = u.answers[1:]
	if f, ok := answer.(func(context.Context) (string, error)); ok {
		return f(ctx)
	}
	if err, ok := answer.(error); ok {
		return "", err
	}
	u.install(answer.(string))
	return answer.(string), nil
}

func (u *upgrades) install(version string) {
	keg := filepath.Join(u.b.prefix, "Caskroom", "terma", version, "terma")
	termaScript(u.t, keg, version)
	if u.removeOld {
		if err := os.RemoveAll(filepath.Dir(u.b.exe)); err != nil {
			u.t.Fatal(err)
		}
	}
	if err := os.Remove(u.b.link); err != nil {
		u.t.Fatal(err)
	}
	if err := os.Symlink(keg, u.b.link); err != nil {
		u.t.Fatal(err)
	}
}

func relayAt(t *testing.T, version, path, github string, u *upgrades) *Client {
	t.Helper()
	started, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	c := &Client{ReleaseKeys: testKeys(), BaseURL: github, Version: version, Binary: started, RunsHomebrew: u != nil}
	if u != nil {
		c.upgrade = u.upgrade
	}
	return c
}

func TestTheRelayUpgradesAPackageManagersInstallThroughIt(t *testing.T) {
	b := newBrewed(t)
	b.brew(t, "exit 0")
	var github publishing
	srv := github.serve(t, "v1.0.1", true)
	configDir, stateDir := t.TempDir(), t.TempDir()

	command := relayAt(t, "1.0.0", b.link, srv.URL, nil)
	if o := command.Auto(context.Background(), configDir, stateDir, b.link, nil); o.Installed != "" || !strings.Contains(o.Notice, "1.0.1") {
		t.Fatalf("a command's pass = %+v, want only the notice", o)
	}

	u := &upgrades{b: b, t: t, answers: []any{"1.0.1"}}
	relay := relayAt(t, "1.0.0", b.link, srv.URL, u)
	if o := relay.Auto(context.Background(), configDir, stateDir, b.link, nil); o.Installed != "1.0.1" || o.Err != nil {
		t.Fatalf("the relay's pass = %+v, want 1.0.1 installed", o)
	}
	if len(u.asked) != 1 || u.asked[0] != (UpgradeRequest{From: "1.0.0", To: "1.0.1", Log: statePath(stateDir, upgradeLogFile), RefreshTaps: true}) {
		t.Fatalf("asked %+v", u.asked)
	}
	if cache := LoadCache(stateDir); cache.Current != "1.0.1" || cache.Latest != "1.0.1" {
		t.Fatalf("the check records %+v", cache)
	}
	if o := relay.Auto(context.Background(), configDir, stateDir, b.link, nil); o != (Outcome{}) {
		t.Fatalf("the pass after = %+v, want nothing to do as the release it installed", o)
	}
	if u, ok := LoadUpdated(stateDir); !ok || u.From != "1.0.0" || u.To != "1.0.1" || u.Through != "Homebrew" || u.Told {
		t.Fatalf("recorded %+v, %v", u, ok)
	}
	if line := TellUpdated(stateDir); line != "terma updated itself in the background: 1.0.0 → 1.0.1 (Homebrew)." {
		t.Fatalf("the next command says %q", line)
	}
	if line := TellUpdated(stateDir); line != "" {
		t.Fatalf("the command after says %q again", line)
	}
}

func TestAReleaseItsPackageManagerDoesNotOfferYetIsTriedAgainSoon(t *testing.T) {
	b := newBrewed(t)
	b.brew(t, "exit 0")
	var github publishing
	srv := github.serve(t, "v1.0.1", true)
	configDir, stateDir := t.TempDir(), t.TempDir()
	notYet := fmt.Errorf("Homebrew left terma at 1.0.0: %w", ErrNotOffered)
	locked := fmt.Errorf("Homebrew could not upgrade terma to 1.0.1: %w", ErrBusy)
	failed := errors.New("Homebrew could not upgrade terma to 1.0.1 (exit status 1)")
	u := &upgrades{b: b, t: t, answers: []any{notYet, locked, notYet, failed}}
	relay := relayAt(t, "1.0.0", b.link, srv.URL, u)
	pass := func() Outcome { return relay.Auto(context.Background(), configDir, stateDir, b.link, nil) }
	ago := func(d time.Duration) {
		cache := LoadCache(stateDir)
		cache.AttemptAt = time.Now().Add(-d)
		SaveCache(stateDir, cache)
	}

	if o := pass(); !errors.Is(o.Err, ErrNotOffered) || LoadCache(stateDir).Retries != 1 {
		t.Fatalf("first pass = %+v, cache %+v", o, LoadCache(stateDir))
	}
	if pass(); len(u.asked) != 1 {
		t.Fatal("asked again at once")
	}
	for i, wait := range []time.Duration{RetryInterval, 2 * RetryInterval} {
		ago(wait - time.Minute)
		if pass(); len(u.asked) != i+1 {
			t.Fatalf("retry %d came before %s", i+1, wait)
		}
		ago(wait + time.Minute)
		if o := pass(); len(u.asked) != i+2 || !retrySoon(o.Err) || LoadCache(stateDir).Retries != i+2 {
			t.Fatalf("retry %d after %s: %+v, asked %d times, cache %+v", i+1, wait, o, len(u.asked), LoadCache(stateDir))
		}
	}
	ago(4*RetryInterval + time.Minute)
	if o := pass(); !errors.Is(o.Err, failed) || len(u.asked) != 4 {
		t.Fatalf("fourth try = %+v, asked %d times", o, len(u.asked))
	}
	for i, r := range u.asked {
		if r.RefreshTaps != (i < tapRefreshes) {
			t.Errorf("try %d updated Homebrew's taps: %v", i+1, r.RefreshTaps)
		}
	}
	if cache := LoadCache(stateDir); cache.Retries != 0 || cache.Failure != failed.Error() {
		t.Fatalf("after a failure the cache is %+v", cache)
	}
	ago(2 * time.Hour)
	if pass(); len(u.asked) != 4 {
		t.Fatal("a failed install was tried again within the day")
	}
	if lookups, _ := github.asked(); lookups != 1 {
		t.Fatalf("%d API lookups for one release tried four times, want the first look's only", lookups)
	}
	if _, ok := LoadUpdated(stateDir); ok {
		t.Fatal("an update that never happened was recorded")
	}
}

func TestALaggingTapInstallsTheReleaseBetween(t *testing.T) {
	b := newBrewed(t)
	b.brew(t, "exit 0")
	var github publishing
	srv := github.serve(t, "v1.0.2", true)
	configDir, stateDir := t.TempDir(), t.TempDir()
	u := &upgrades{b: b, t: t, answers: []any{"1.0.1"}}
	relay := relayAt(t, "1.0.0", b.link, srv.URL, u)
	if o := relay.Auto(context.Background(), configDir, stateDir, b.link, nil); o.Installed != "1.0.1" || o.Err != nil {
		t.Fatalf("the relay's pass = %+v, want 1.0.1 installed", o)
	}
	cache := LoadCache(stateDir)
	if cache.Current != "1.0.1" || cache.Latest != "1.0.2" || cache.Attempted != "1.0.2" || cache.Retries != 1 {
		t.Fatalf("the check records %+v", cache)
	}
	if u, ok := LoadUpdated(stateDir); !ok || u.From != "1.0.0" || u.To != "1.0.1" {
		t.Fatalf("recorded %+v, %v", u, ok)
	}
}

func TestTheRelayRunningFromItsKegUpgradesThroughTheLink(t *testing.T) {
	for _, removeOld := range []bool{true, false} {
		t.Run(fmt.Sprintf("old keg removed %v", removeOld), func(t *testing.T) {
			b := newBrewed(t)
			b.brew(t, "exit 0")
			var github publishing
			srv := github.serve(t, "v1.0.1", true)
			configDir, stateDir := t.TempDir(), t.TempDir()
			if i := InstallOf(b.exe, "1.0.0"); i.Terma() != b.link {
				t.Fatalf("the keg's install restarts from %s, not the link", i.Terma())
			}
			u := &upgrades{b: b, t: t, answers: []any{"1.0.1"}, removeOld: removeOld}
			relay := relayAt(t, "1.0.0", b.exe, srv.URL, u)
			if o := relay.Auto(context.Background(), configDir, stateDir, b.exe, nil); o.Installed != "1.0.1" {
				t.Fatalf("the relay's pass = %+v, want 1.0.1 installed", o)
			}
			if o := relay.Auto(context.Background(), configDir, stateDir, b.exe, nil); !o.Replaced {
				t.Fatalf("the pass after = %+v, want the keg it ran from taken for replaced", o)
			}
			if got, err := InstalledVersion(t.Context(), b.link); got != "1.0.1" || err != nil {
				t.Fatalf("the link runs %q, %v", got, err)
			}
		})
	}
}

func TestAnUpgradeTheRelayWasStoppedDuringIsSaidByTheNext(t *testing.T) {
	said := "terma updated itself in the background: 1.0.0 → 1.0.1 (Homebrew)."
	for _, tc := range []struct {
		name      string
		stop      error
		installed time.Duration
		want      string
	}{
		{"left running, installed meanwhile", fmt.Errorf("%w: %w", context.Canceled, errLeftRunning), 2 * time.Minute, said},
		{"left running, installed long after", fmt.Errorf("%w: %w", context.Canceled, errLeftRunning), 2 * time.Hour, ""},
		{"nothing left running", context.Canceled, 2 * time.Minute, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := newBrewed(t)
			b.brew(t, "exit 0")
			var github publishing
			srv := github.serve(t, "v1.0.1", true)
			configDir, stateDir := t.TempDir(), t.TempDir()
			ctx, stop := context.WithCancel(context.Background())
			u := &upgrades{b: b, t: t}
			u.answers = []any{func(context.Context) (string, error) {
				stop()
				return "", tc.stop
			}}
			if o := relayAt(t, "1.0.0", b.link, srv.URL, u).Auto(ctx, configDir, stateDir, b.link, nil); o.Installed != "" {
				t.Fatalf("the stopped relay's pass = %+v", o)
			}
			cache := LoadCache(stateDir)
			if cache.Interrupted.IsZero() == errors.Is(tc.stop, errLeftRunning) || !cache.Stopped || cache.held(cache.Latest, "1.0.0", time.Now()) {
				t.Fatalf("after the stop the attempt is %+v", cache.Attempt)
			}
			u.install("1.0.1")
			keg := filepath.Join(b.prefix, "Caskroom", "terma", "1.0.1")
			at := cache.AttemptAt.Add(tc.installed)
			if err := os.Chtimes(keg, at, at); err != nil {
				t.Fatal(err)
			}
			next := relayAt(t, "1.0.1", b.link, srv.URL, &upgrades{b: b, t: t})
			if o := next.Auto(context.Background(), configDir, stateDir, b.link, nil); o != (Outcome{}) {
				t.Fatalf("the next relay's pass = %+v", o)
			}
			if line := TellUpdated(stateDir); line != tc.want {
				t.Fatalf("the next command says %q, want %q", line, tc.want)
			}
		})
	}
}

func TestAnUpdateACommandMadeIsToldOnce(t *testing.T) {
	unixLayouts(t)
	var github publishing
	srv := github.serve(t, "v1.0.1", true)
	exe, started := oldBinary(t)
	stateDir := t.TempDir()
	c := &Client{ReleaseKeys: testKeys(), BaseURL: srv.URL, HTTP: srv.Client(), Version: "1.0.0", Binary: started}
	var out strings.Builder
	c.Maintain(context.Background(), t.TempDir(), stateDir, exe, &out)
	if !strings.Contains(out.String(), "Updated terma to 1.0.1") {
		t.Fatalf("Maintain said %q", out.String())
	}
	if u, ok := LoadUpdated(stateDir); !ok || !u.Told || u.How() != "in place" {
		t.Fatalf("recorded %+v, %v", u, ok)
	}
	if line := TellUpdated(stateDir); line != "" {
		t.Fatalf("the next command says %q again", line)
	}
}

func TestACommandsUpdateRunsTheNewBinarysPostUpdate(t *testing.T) {
	unixLayouts(t)
	var github publishing
	srv := github.serve(t, "v1.0.1", true)
	exe, started := oldBinary(t)
	stateDir := t.TempDir()
	var ran []string
	c := &Client{ReleaseKeys: testKeys(), BaseURL: srv.URL, HTTP: srv.Client(), Version: "1.0.0", Binary: started,
		PostUpdate: func(_ context.Context, terma string) {
			unlock, err := Lock(stateDir)
			if err != nil {
				t.Errorf("post-update ran while the update still held its lock: %v", err)
			} else {
				unlock()
			}
			ran = append(ran, terma)
		}}
	for range 2 {
		c.Maintain(context.Background(), t.TempDir(), stateDir, exe, io.Discard)
	}
	if len(ran) != 1 || ran[0] != exe {
		t.Fatalf("post-update ran with %v, want once with %s", ran, exe)
	}
}

func TestMaintainSkipsPostUpdateWithoutAnInstall(t *testing.T) {
	b := newBrewed(t)
	b.brew(t, "exit 0")
	u := &upgrades{b: b, t: t, answers: []any{errors.New("upgrade failed")}}
	c := relayAt(t, "1.0.0", b.link, "offline", u)
	c.PostUpdate = func(_ context.Context, path string) { t.Errorf("ran %s post-update without an install", path) }
	configDir, stateDir := t.TempDir(), lookedBefore(t, c.Version)
	var out strings.Builder
	c.Maintain(t.Context(), configDir, stateDir, b.link, &out)
	if out.Len() != 0 || len(u.asked) != 0 {
		t.Fatalf("unexpected update on the current release: %s", &out)
	}
	SaveCache(stateDir, Cache{CheckedAt: time.Now(), Current: c.Version, Latest: "1.0.1", Published: time.Now()})
	c.Maintain(t.Context(), configDir, stateDir, b.link, &out)
	if !strings.Contains(out.String(), "upgrade failed") {
		t.Fatalf("missing upgrade error: %s", &out)
	}
}

func TestARelayStoppingDuringItsLookStartsNoInstall(t *testing.T) {
	b := newBrewed(t)
	b.brew(t, "exit 0")
	var github publishing
	srv := github.serve(t, "v1.0.1", true)
	configDir, stateDir := t.TempDir(), t.TempDir()
	u := &upgrades{b: b, t: t, answers: []any{fmt.Errorf("Homebrew left terma at 1.0.0: %w", ErrNotOffered)}}
	relay := relayAt(t, "1.0.0", b.link, srv.URL, u)
	relay.Auto(context.Background(), configDir, stateDir, b.link, nil)
	cache := LoadCache(stateDir)
	cache.AttemptAt = time.Now().Add(-RetryInterval - time.Minute)
	SaveCache(stateDir, cache)
	before := LoadCache(stateDir).Attempt

	ctx, stop := context.WithCancel(context.Background())
	stop()
	if o := relay.Auto(ctx, configDir, stateDir, b.link, nil); o.Installed != "" || o.Err != nil {
		t.Fatalf("the stopping relay's pass = %+v", o)
	}
	if len(u.asked) != 1 {
		t.Fatalf("the package manager ran %d times, the second as the relay stopped", len(u.asked))
	}
	if after := LoadCache(stateDir).Attempt; after != before {
		t.Fatalf("the stopping relay recorded an attempt: %+v, was %+v", after, before)
	}
}

func TestARetryThatFindsTheLeftUpgradeBusyStillClaimsIt(t *testing.T) {
	b := newBrewed(t)
	b.brew(t, "exit 0")
	var github publishing
	srv := github.serve(t, "v1.0.1", true)
	configDir, stateDir := t.TempDir(), t.TempDir()
	ctx, stop := context.WithCancel(context.Background())
	u := &upgrades{b: b, t: t}
	u.answers = []any{
		func(context.Context) (string, error) {
			stop()
			return "", fmt.Errorf("%w: %w", context.Canceled, errLeftRunning)
		},
		fmt.Errorf("Homebrew could not upgrade terma to 1.0.1: %w", ErrBusy),
	}
	relayAt(t, "1.0.0", b.link, srv.URL, u).Auto(ctx, configDir, stateDir, b.link, nil)
	again := relayAt(t, "1.0.0", b.link, srv.URL, u)
	if o := again.Auto(context.Background(), configDir, stateDir, b.link, nil); !errors.Is(o.Err, ErrBusy) {
		t.Fatalf("the retry = %+v, want Homebrew busy", o)
	}
	if cache := LoadCache(stateDir); cache.Interrupted.IsZero() || cache.Retries != 1 {
		t.Fatalf("after the busy retry the attempt is %+v", cache.Attempt)
	}
	u.install("1.0.1")
	next := relayAt(t, "1.0.1", b.link, srv.URL, &upgrades{b: b, t: t})
	next.Auto(context.Background(), configDir, stateDir, b.link, nil)
	if line := TellUpdated(stateDir); line != "terma updated itself in the background: 1.0.0 → 1.0.1 (Homebrew)." {
		t.Fatalf("the next command says %q", line)
	}
}

func TestOnlyAnInstallByHandUnclaims(t *testing.T) {
	stateDir := t.TempDir()
	began := time.Now()
	SaveCache(stateDir, Cache{Current: "1.0.0", Latest: "1.0.1",
		AttemptAt: began, Attempted: "1.0.1", AttemptedBy: "1.0.0", Stopped: true, Interrupted: began, InterruptedLast: began})
	Checked(stateDir, "1.0.0", &Release{TagName: "v1.0.1", PublishedAt: time.Now()})
	if cache := LoadCache(stateDir); !cache.landed("1.0.1", began.Add(time.Minute)) {
		t.Fatalf("terma update --check took the claim off: %+v", cache.Attempt)
	}
	InstalledByHand(stateDir)
	if cache := LoadCache(stateDir); cache.landed("1.0.1", began.Add(time.Minute)) {
		t.Fatalf("an install by hand is still claimed: %+v", cache.Attempt)
	}
}

func TestAGlobalNpmInstallUpdatesInPlaceWithoutNpm(t *testing.T) {
	unixLayouts(t)
	t.Setenv("PATH", "/usr/bin:/bin")
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	prefix := filepath.Join(root, "node")
	vendor := npmGlobal(t, prefix)
	if err := os.WriteFile(vendor, []byte("old binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	ran := filepath.Join(root, "npm-ran")
	script(t, filepath.Join(prefix, "bin", "npm"), "touch "+ran+"; exit 1")
	if i := InstallOf(vendor, "1.0.0"); i.Method != semconv.TermaInstallMethodNpm || !i.CanUpdate() {
		t.Fatalf("the global npm install is %s, CanUpdate %v", i.Method, i.CanUpdate())
	}
	var github publishing
	srv := github.serve(t, "v1.0.1", true)
	started, err := os.Stat(vendor)
	if err != nil {
		t.Fatal(err)
	}
	stateDir := t.TempDir()
	relay := &Client{ReleaseKeys: testKeys(), BaseURL: srv.URL, HTTP: srv.Client(), Version: "1.0.0", Binary: started, RunsHomebrew: true}
	if o := relay.Auto(context.Background(), t.TempDir(), stateDir, vendor, nil); o.Installed != "1.0.1" || o.Err != nil {
		t.Fatalf("the relay's pass = %+v, want 1.0.1 installed in place", o)
	}
	if got := installedAt(t, vendor); got != "terma v1.0.1" {
		t.Fatalf("the vendor binary is %q", got)
	}
	if _, err := os.Stat(ran); err == nil {
		t.Fatal("the relay ran npm")
	}
	if line := TellUpdated(stateDir); line != "terma updated itself in the background: 1.0.0 → 1.0.1 (npm package, in place)." {
		t.Fatalf("the next command says %q", line)
	}
}
