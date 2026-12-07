package selfupdate

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

type publishing struct {
	mu              sync.Mutex
	tag             string
	built           bool
	absent          string
	open            string
	pulled          string
	refuseAPI       int
	refuse          int
	duringArchive   func(r *http.Request)
	lookups, probes int
	agents          map[string]bool
}

const laterLine = "v9.0.0"

func binaryOf(tag string) []byte { return []byte("terma " + tag) }

func (p *publishing) serve(t *testing.T, tag string, built bool) *httptest.Server {
	t.Helper()
	p.tag, p.built, p.agents = tag, built, map[string]bool{}
	archiveName := AssetName(runtime.GOOS, runtime.GOARCH)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.agents[r.Header.Get("User-Agent")] = true
		base := "http://" + r.Host
		archive := archiveWith(t, "terma", binaryOf(p.tag))
		sum := sha256.Sum256(archive)
		sums := fmt.Appendf(nil, "%x  %s\n", sum, archiveName)
		switch name, download := strings.CutPrefix(r.URL.Path, "/"+Repo+"/releases/download/"+p.tag+"/"); {
		case strings.HasPrefix(r.URL.Path, "/"+Repo+"/releases/tag/"):
			tag := strings.TrimPrefix(r.URL.Path, "/"+Repo+"/releases/tag/")
			if tag == laterLine || tag == "v"+p.pulled || InLine(Line(p.tag), tag) && !Newer(p.tag, tag) {
				w.WriteHeader(http.StatusOK)
			} else {
				w.WriteHeader(http.StatusNotFound)
			}
		case p.pulled != "" && strings.HasPrefix(r.URL.Path, "/"+Repo+"/releases/download/v"+p.pulled+"/"):
			w.WriteHeader(http.StatusNotFound)
		case download:
			p.probes++
			switch {
			case p.refuse != 0:
				w.WriteHeader(p.refuse)
			case !p.built || name == p.absent:
				w.WriteHeader(http.StatusNotFound)
			default:
				w.Header().Set("Location", "https://release-assets.githubusercontent.com/"+name)
				w.WriteHeader(http.StatusFound)
			}
		case p.refuseAPI != 0 && strings.HasPrefix(r.URL.Path, "/repos/"):
			w.WriteHeader(p.refuseAPI)
		case r.URL.Path == "/repos/"+Repo+"/releases", r.URL.Path == "/repos/"+Repo+"/releases/tags/"+p.tag:
			p.lookups++
			rel := Release{TagName: p.tag, PublishedAt: time.Now()}
			for name, path := range map[string]string{archiveName: "/archive", checksumsName: "/sums", SignatureName: "/sig"} {
				if !p.built || name == p.absent {
					continue
				}
				state := "uploaded"
				if name == p.open {
					state = "open"
				}
				rel.Assets = append(rel.Assets, Asset{Name: name, URL: base + path, State: state})
			}
			later := Release{TagName: laterLine, PublishedAt: time.Now().Add(-2 * SoakTime), Assets: builtAssets()}
			if strings.HasSuffix(r.URL.Path, "/releases") {
				_ = json.NewEncoder(w).Encode([]Release{later, rel})
			} else {
				_ = json.NewEncoder(w).Encode(rel)
			}
		case r.URL.Path == "/sums":
			_, _ = w.Write(sums)
		case r.URL.Path == "/sig":
			_, _ = w.Write(testSign(p.tag, sums))
		case r.URL.Path == "/archive":
			if p.duringArchive != nil {
				p.duringArchive(r)
			}
			_, _ = w.Write(archive)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func (p *publishing) change(to func(p *publishing)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	to(p)
}

func (p *publishing) asked() (lookups, probes int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.lookups, p.probes
}

func (p *publishing) askedAs() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Sorted(maps.Keys(p.agents))
}

func builtAssets() []Asset {
	return []Asset{{Name: AssetName(runtime.GOOS, runtime.GOARCH)}, {Name: checksumsName}, {Name: SignatureName}}
}

func installedAt(t *testing.T, exe string) string {
	t.Helper()
	data, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func lookedBefore(t *testing.T, version string) string {
	t.Helper()
	stateDir := t.TempDir()
	SaveCache(stateDir, Cache{CheckedAt: time.Now().Add(-time.Minute), Current: version, Latest: version, Published: time.Now().Add(-2 * SoakTime)})
	return stateDir
}

func TestAProcessInstallsTheReleaseAfterTheOneItInstalled(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("in-place updates are Unix-only")
	}
	var github publishing
	srv := github.serve(t, "v1.0.1", true)
	configDir, stateDir := t.TempDir(), t.TempDir()
	exe, started := oldBinary(t)
	c := &Client{ReleaseKeys: testKeys(), BaseURL: srv.URL, HTTP: srv.Client(), Version: "1.0.0", Binary: started}
	if o := c.Auto(context.Background(), configDir, stateDir, exe, nil); o.Installed != "1.0.1" || installedAt(t, exe) != "terma v1.0.1" {
		t.Fatalf("Auto = %+v, binary %q; want 1.0.1 installed", o, installedAt(t, exe))
	}
	if o := c.Auto(context.Background(), configDir, stateDir, exe, nil); o != (Outcome{}) {
		t.Fatalf("Auto = %+v on the release it installed, want nothing to do", o)
	}
	github.change(func(p *publishing) { p.tag = "v1.0.2" })
	if o := c.Auto(context.Background(), configDir, stateDir, exe, nil); o.Installed != "1.0.2" || installedAt(t, exe) != "terma v1.0.2" {
		t.Fatalf("Auto = %+v, binary %q; want 1.0.2 installed over the 1.0.1 it installed", o, installedAt(t, exe))
	}
	if cache := LoadCache(stateDir); cache.Current != "1.0.2" || cache.Latest != "1.0.2" || cache.AttemptedBy != "1.0.0" {
		t.Fatalf("the check records %+v, want 1.0.2 current and latest, tried by the 1.0.0 that runs", cache)
	}
	if lookups, _ := github.asked(); lookups != 2 {
		t.Fatalf("%d API lookups for two releases", lookups)
	}
	if got := github.askedAs(); !slices.Equal(got, []string{userAgentPrefix + "1.0.0"}) {
		t.Fatalf("asked as %v, want only the build that is running", got)
	}
	next := exe + ".next"
	if err := os.WriteFile(next, []byte("by hand"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(next, exe); err != nil {
		t.Fatal(err)
	}
	github.change(func(p *publishing) { p.tag = "v1.0.3" })
	if o := c.Auto(context.Background(), configDir, stateDir, exe, nil); !o.Replaced || installedAt(t, exe) != "by hand" {
		t.Fatalf("Auto = %+v, binary %q; want another install's binary left in place", o, installedAt(t, exe))
	}
}

func TestAReleaseStillBeingBuiltIsWaitedFor(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("in-place updates are Unix-only")
	}
	var github publishing
	srv := github.serve(t, "v1.0.1", false)
	configDir, stateDir := t.TempDir(), lookedBefore(t, "1.0.0")
	exe, started := oldBinary(t)
	c := &Client{ReleaseKeys: testKeys(), BaseURL: srv.URL, HTTP: srv.Client(), Version: "1.0.0", Binary: started}
	for pass := 1; pass <= 3; pass++ {
		if o := c.Auto(context.Background(), configDir, stateDir, exe, nil); o != (Outcome{}) {
			t.Fatalf("pass %d: Auto = %+v on a release with no files yet, want nothing done or said", pass, o)
		}
		cache := LoadCache(stateDir)
		if cache.Attempted != "" || !cache.AttemptAt.IsZero() || cache.Failed || cache.Latest != "1.0.1" || !cache.Unbuilt {
			t.Fatalf("pass %d: the check records %+v, want 1.0.1 found unbuilt and no attempt or failure", pass, cache)
		}
		if lookups, probes := github.asked(); lookups != 0 || probes != pass {
			t.Fatalf("pass %d: %d API lookups and %d download probes, want none and one a pass", pass, lookups, probes)
		}
	}
	notifying := t.TempDir()
	if err := SavePreferences(notifying, Preferences{Auto: false}); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	c.Maintain(context.Background(), configDir, stateDir, exe, &out)
	c.Maintain(context.Background(), notifying, stateDir, exe, &out)
	if _, probes := github.asked(); out.Len() != 0 || probes != 3 || installedAt(t, exe) != "old binary" {
		t.Fatalf("commands said %q and made %d download probes of a release that cannot be installed yet", &out, probes-3)
	}
	github.change(func(p *publishing) { p.built = true })
	if o := c.Auto(context.Background(), configDir, stateDir, exe, nil); o.Installed != "1.0.1" || installedAt(t, exe) != "terma v1.0.1" {
		t.Fatalf("Auto = %+v, binary %q; want 1.0.1 installed once it was built", o, installedAt(t, exe))
	}
	if lookups, _ := github.asked(); lookups != 1 {
		t.Fatalf("%d API lookups for a release that waited for its build, want one", lookups)
	}
}

func TestAReleaseIsBuiltOnlyWithAllItsFiles(t *testing.T) {
	t.Parallel()
	archiveName := AssetName(runtime.GOOS, runtime.GOARCH)
	for _, tc := range []struct {
		absent string
		probes int
	}{{"", 3}, {SignatureName, 1}, {checksumsName, 2}, {archiveName, 3}} {
		github := publishing{absent: tc.absent}
		srv := github.serve(t, "v1.0.1", true)
		c := &Client{BaseURL: srv.URL, HTTP: srv.Client(), Version: "1.0.0"}
		built, err := c.built(context.Background(), "1.0.1")
		if _, probes := github.asked(); err != nil || built != (tc.absent == "") || probes != tc.probes {
			t.Errorf("without %q: built = %v, %v after %d probes; want %d probes", tc.absent, built, err, probes, tc.probes)
		}
	}
}

func TestAReleaseTheAPIStillListsAsUploadingIsWaitedFor(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("in-place updates are Unix-only")
	}
	github := publishing{open: AssetName(runtime.GOOS, runtime.GOARCH)}
	srv := github.serve(t, "v1.0.1", true)
	configDir, stateDir := t.TempDir(), lookedBefore(t, "1.0.0")
	exe, started := oldBinary(t)
	c := &Client{ReleaseKeys: testKeys(), BaseURL: srv.URL, HTTP: srv.Client(), Version: "1.0.0", Binary: started}
	if o := c.Auto(context.Background(), configDir, stateDir, exe, nil); o != (Outcome{}) {
		t.Fatalf("Auto = %+v on a release whose archive is still being sent, want nothing done or said", o)
	}
	if cache := LoadCache(stateDir); cache.Attempted != "" || !cache.Unbuilt || installedAt(t, exe) != "old binary" {
		t.Fatalf("the check records %+v, want 1.0.1 unbuilt and no attempt", cache)
	}
	github.change(func(p *publishing) { p.open = "" })
	if o := c.Auto(context.Background(), configDir, stateDir, exe, nil); o.Installed != "1.0.1" || installedAt(t, exe) != "terma v1.0.1" {
		t.Fatalf("Auto = %+v, binary %q; want 1.0.1 installed once the API had it whole", o, installedAt(t, exe))
	}
}

func TestAReleaseThatFollowedUnbuiltIsNotAttempted(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("in-place updates are Unix-only")
	}
	var github publishing
	srv := github.serve(t, "v1.0.2", false)
	stateDir := t.TempDir()
	exe, started := oldBinary(t)
	SaveCache(stateDir, Cache{CheckedAt: time.Now(), Current: "1.0.0", Latest: "1.0.1", Published: time.Now()})
	c := &Client{ReleaseKeys: testKeys(), BaseURL: srv.URL, HTTP: srv.Client(), Version: "1.0.0", Binary: started}
	var out bytes.Buffer
	c.Maintain(context.Background(), t.TempDir(), stateDir, exe, &out)
	cache := LoadCache(stateDir)
	if cache.Latest != "1.0.2" || !cache.Unbuilt || cache.Attempted != "" || cache.Failed || out.Len() != 0 || installedAt(t, exe) != "old binary" {
		t.Fatalf("the check records %+v and the command said %q; want 1.0.2 found unbuilt, nothing tried or said", cache, &out)
	}
}

func TestALookCutShortByItsProcessStoppingIsNoFailedLook(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		every time.Duration
		last  Cache
	}{
		{"during the look", 0, Cache{CheckedAt: time.Now().Add(-time.Minute), Current: "1.0.0", Latest: "1.0.0", Published: time.Now()}},
		{"during the lookup before an install", CommandCheckInterval, Cache{CheckedAt: time.Now(), Current: "1.0.0", Latest: "1.0.1", Published: time.Now()}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var github publishing
			srv := github.serve(t, "v1.0.1", true)
			stateDir := t.TempDir()
			exe, started := oldBinary(t)
			SaveCache(stateDir, tc.last)
			stopped, stop := context.WithCancel(context.Background())
			stop()
			c := &Client{ReleaseKeys: testKeys(), BaseURL: srv.URL, HTTP: srv.Client(), Version: "1.0.0", Binary: started}
			if o := c.auto(stopped, tc.every, t.TempDir(), stateDir, exe, nil); o.Installed != "" {
				t.Fatalf("auto = %+v from a process told to stop", o)
			}
			if cache := LoadCache(stateDir); cache.Failed || cache.Failures != 0 || !cache.CheckedAt.Equal(tc.last.CheckedAt) {
				t.Fatalf("a look its process was stopped during left %+v, want the record as it was", cache)
			}
		})
	}
}

func TestARefusedDownloadProbeIsAFailedLook(t *testing.T) {
	t.Parallel()
	github := publishing{refuse: http.StatusTooManyRequests}
	srv := github.serve(t, "v1.0.1", true)
	stateDir := lookedBefore(t, "1.0.0")
	exe, started := oldBinary(t)
	c := &Client{ReleaseKeys: testKeys(), BaseURL: srv.URL, HTTP: srv.Client(), Version: "1.0.0", Binary: started}
	for pass := 1; pass <= 2; pass++ {
		if o := c.Auto(context.Background(), t.TempDir(), stateDir, exe, nil); o != (Outcome{}) {
			t.Fatalf("pass %d: Auto = %+v, want nothing done", pass, o)
		}
		cache := LoadCache(stateDir)
		if !cache.Failed || cache.Failures != 1 || cache.Attempted != "" || cache.Latest != "1.0.0" {
			t.Fatalf("pass %d: the check records %+v, want one failed look and no attempt", pass, cache)
		}
		if lookups, probes := github.asked(); lookups != 0 || probes != 1 {
			t.Fatalf("pass %d: %d API lookups and %d download probes after the download page refused", pass, lookups, probes)
		}
	}
}

func TestAnInstallCutShortByItsProcessStoppingIsNoAttempt(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("in-place updates are Unix-only")
	}
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	github := publishing{duringArchive: func(r *http.Request) {
		stop()
		<-r.Context().Done()
	}}
	srv := github.serve(t, "v1.0.1", true)
	configDir, stateDir := t.TempDir(), t.TempDir()
	exe, started := oldBinary(t)
	c := &Client{ReleaseKeys: testKeys(), BaseURL: srv.URL, HTTP: srv.Client(), Version: "1.0.0", Binary: started}
	if o := c.Auto(ctx, configDir, stateDir, exe, nil); !errors.Is(o.Err, context.Canceled) || o.Installed != "" {
		t.Fatalf("Auto = %+v, want the install cut short", o)
	}
	if cache := LoadCache(stateDir); !cache.Stopped || cache.held(cache.Latest, "1.0.0", time.Now()) {
		t.Fatalf("an install its process was stopped during holds its release back: %+v", cache)
	}
	github.change(func(p *publishing) { p.duringArchive = nil })
	next := &Client{ReleaseKeys: testKeys(), BaseURL: srv.URL, HTTP: srv.Client(), Version: "1.0.0", Binary: started}
	if o := next.Auto(context.Background(), configDir, stateDir, exe, nil); o.Installed != "1.0.1" {
		t.Fatalf("Auto = %+v, want the next process to install 1.0.1 at once", o)
	}
}

func TestALaterBuildIsNotHeldBackByAnEarlierBuildsFailedInstall(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("in-place updates are Unix-only")
	}
	for _, tc := range []struct {
		name               string
		running, installed string
		triedBy            string
		installs           bool
	}{
		{"tried by an earlier build", "1.0.1", "", "1.0.0", true},
		{"tried by this build", "1.0.1", "", "1.0.1", false},
		{"tried by a build that did not say", "1.0.1", "", "", false},
		{"tried by a later build", "1.0.0", "1.0.1", "1.0.1", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var github publishing
			srv := github.serve(t, "v1.0.2", true)
			stateDir := t.TempDir()
			exe, started := oldBinary(t)
			SaveCache(stateDir, Cache{CheckedAt: time.Now(), Current: "1.0.1", Latest: "1.0.2", Published: time.Now(),
				AttemptAt: time.Now(), Attempted: "1.0.2", AttemptedBy: tc.triedBy})
			c := &Client{ReleaseKeys: testKeys(), BaseURL: srv.URL, HTTP: srv.Client(), Version: tc.running, installed: tc.installed, Binary: started}
			o := c.Auto(context.Background(), t.TempDir(), stateDir, exe, nil)
			if installed := o.Installed == "1.0.2"; installed != tc.installs || o.Err != nil {
				t.Fatalf("Auto = %+v, want 1.0.2 installed: %v", o, tc.installs)
			}
		})
	}
}

func TestABinaryChangedInPlaceIsAnotherInstalls(t *testing.T) {
	t.Parallel()
	exe, started := oldBinary(t)
	c := &Client{Version: "1.0.0", Binary: started}
	if c.Replaced(exe) {
		t.Fatal("the binary the process started from counts as replaced")
	}
	later := started.ModTime().Add(time.Minute)
	if err := os.Chtimes(exe, later, later); err != nil {
		t.Fatal(err)
	}
	if !c.Replaced(exe) {
		t.Fatal("a binary of the same size and a later time still counts as the one the process started from")
	}
	if err := os.Chtimes(exe, started.ModTime(), started.ModTime()); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exe, []byte("another install's, written over it"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(exe, started.ModTime(), started.ModTime()); err != nil {
		t.Fatal(err)
	}
	if !c.Replaced(exe) {
		t.Fatal("a binary rewritten in place still counts as the one the process started from")
	}
}

func TestAReleaseIsReadyOnceItsFilesAreUploaded(t *testing.T) {
	t.Parallel()
	whole := []Asset{{Name: "terma_Linux_arm64.tar.gz", State: "uploaded"}, {Name: checksumsName, State: "uploaded"}, {Name: SignatureName, State: "uploaded"}}
	if _, _, _, err := PickAsset(&Release{TagName: "v1.2.3", Assets: whole}, "linux", "arm64"); err != nil {
		t.Fatalf("a whole release: %v", err)
	}
	if _, _, _, err := PickAsset(&Release{TagName: "v1.2.3"}, "linux", "arm64"); !errors.Is(err, ErrNotReady) {
		t.Fatalf("a release with no files = %v, want ErrNotReady", err)
	}
	for missing := range whole {
		for _, how := range []string{"absent", "open"} {
			assets := slices.Clone(whole)
			if how == "open" {
				assets[missing].State = "open"
			} else {
				assets = slices.Delete(assets, missing, missing+1)
			}
			_, _, _, err := PickAsset(&Release{TagName: "v1.2.3", Assets: assets}, "linux", "arm64")
			if !errors.Is(err, ErrNotReady) {
				t.Errorf("%s %s = %v, want ErrNotReady", whole[missing].Name, how, err)
			}
			if unsigned := whole[missing].Name == SignatureName; errors.Is(err, ErrUnsigned) != unsigned {
				t.Errorf("%s %s = %v, want ErrUnsigned: %v", whole[missing].Name, how, err, unsigned)
			}
		}
	}
}

func TestADeletedHigherReleaseHidesNoBuiltOneBeforeIt(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("in-place updates are Unix-only")
	}
	github := publishing{pulled: "1.0.2"}
	srv := github.serve(t, "v1.0.1", true)
	complete := Cache{CheckedAt: time.Now().Add(-time.Minute), Current: "1.0.0", Latest: "1.0.0", Published: time.Now().Add(-time.Hour)}

	stateDir := t.TempDir()
	SaveCache(stateDir, complete)
	exe, started := oldBinary(t)
	c := &Client{ReleaseKeys: testKeys(), BaseURL: srv.URL, HTTP: srv.Client(), Version: "1.0.0", Binary: started}
	if o := c.Auto(context.Background(), t.TempDir(), stateDir, exe, nil); o.Installed != "1.0.1" || installedAt(t, exe) != "terma v1.0.1" {
		t.Fatalf("Auto = %+v, binary %q; want 1.0.1 installed", o, installedAt(t, exe))
	}

	stateDir, configDir := t.TempDir(), t.TempDir()
	SaveCache(stateDir, complete)
	if err := SavePreferences(configDir, Preferences{Auto: false}); err != nil {
		t.Fatal(err)
	}
	exe, started = oldBinary(t)
	c = &Client{ReleaseKeys: testKeys(), BaseURL: srv.URL, HTTP: srv.Client(), Version: "1.0.0", Binary: started}
	for pass := range 2 {
		before, _ := github.asked()
		o := c.Auto(context.Background(), configDir, stateDir, exe, nil)
		lookups, _ := github.asked()
		if !strings.Contains(o.Notice, "1.0.1") || pass == 1 && lookups != before {
			t.Fatalf("pass %d = %+v after %d API lookups; want 1.0.1 named, the second pass without the API", pass, o, lookups-before)
		}
	}
}

func TestAnUnconfirmedReleaseIsNeitherInstalledNorAnnounced(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("in-place updates are Unix-only")
	}
	for _, github := range []*publishing{{refuse: http.StatusServiceUnavailable}, {pulled: "1.0.1", refuseAPI: http.StatusTooManyRequests}} {
		srv := github.serve(t, "v1.0.1", true)
		if github.pulled != "" {
			github.change(func(p *publishing) { p.tag = "v1.0.0" })
		}
		stateDir := t.TempDir()
		SaveCache(stateDir, Cache{CheckedAt: time.Now().Add(-time.Minute), Current: "1.0.0", Latest: "1.0.1", Published: time.Now().Add(-time.Hour)})
		exe, started := oldBinary(t)
		c := &Client{ReleaseKeys: testKeys(), BaseURL: srv.URL, HTTP: srv.Client(), Version: "1.0.0", Binary: started}
		o := c.Auto(context.Background(), t.TempDir(), stateDir, exe, nil)
		if cache := LoadCache(stateDir); o.Installed != "" || github.pulled != "" && o.Notice != "" || !cache.Failed || installedAt(t, exe) != "old binary" {
			t.Fatalf("refuse %d, pulled %q: Auto = %+v, check %+v; want a failed look, nothing installed", github.refuse, github.pulled, o, cache)
		}
	}
}
