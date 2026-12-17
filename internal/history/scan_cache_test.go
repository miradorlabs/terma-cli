package history

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/relay"
)

type countingSource struct {
	*stubHistorySource
	reads atomic.Int32
}

func (c *countingSource) ReadHistory(ctx context.Context, f agents.HistoryFile, opts agents.HistoryReadOptions, emit func(agents.HistorySegment) error) error {
	c.reads.Add(1)
	return c.stubHistorySource.ReadHistory(ctx, f, opts, emit)
}

type statterSource struct {
	*countingSource
}

func (s *statterSource) StatHistorySession(context.Context, agents.HistoryFile, []agents.HistoryFile) (agents.HistorySessionSnapshot, error) {
	return agents.HistorySessionSnapshot{ModTime: time.Now(), Size: 1}, nil
}

type uncacheableSource struct {
	*countingSource
}

func (uncacheableSource) ScanUncacheable() bool { return true }

type cacheRig struct {
	t        *testing.T
	stateDir string
	repo     string
	src      *countingSource
	resolver *cwdResolver
}

func newCacheRig(t *testing.T) *cacheRig {
	t.Helper()
	repo := initTestGitRepo(t, "https://github.com/org-a/repo-a.git")
	dir := t.TempDir()
	r := &cacheRig{t: t, stateDir: t.TempDir(), repo: repo}
	src := &stubHistorySource{source: "claude", segments: map[string][]agents.HistorySegment{}}
	for i := range 3 {
		id := fmt.Sprintf("s-%d", i)
		path := filepath.Join(dir, id+".jsonl")
		writeAged(t, path, "body-"+id, poisonNow.Add(-48*time.Hour))
		src.files = append(src.files, agents.HistoryFile{SourceSystem: "claude", SessionID: id, Path: path, ModTime: poisonNow.Add(-48 * time.Hour)})
		seg := makeNativeSegment("claude", id, repo, "PROMPT_"+id, poisonNow.Add(-48*time.Hour))
		seg.FallbackRepoURL = "https://user:secret@github.com/org-a/repo-a.git?token=abc#frag"
		src.segments[id] = []agents.HistorySegment{seg}
	}
	r.src = &countingSource{stubHistorySource: src}
	r.resolver = r.newResolver(true)
	return r
}

func writeAged(t *testing.T, path, body string, at time.Time) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
}

func (r *cacheRig) newResolver(selected bool) *cwdResolver {
	st := singleProjectRoutingState(poisonNow, "acc1", "org-a", "project-a", "github.com/org-a/repo-a", true, true)
	if !selected {
		st.Projects = nil
	}
	return newCwdResolver(st, "", false, "", "", poisonNow)
}

func (r *cacheRig) scan(src agents.HistorySource, resolver *cwdResolver, files []agents.HistoryFile) []fileScan {
	r.t.Helper()
	store, err := OpenStoreForUpload(r.stateDir, "acc1", "default")
	if err != nil {
		r.t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	cache := newScanCache(Options{worktrees: map[string]worktreeOrigin{}, store: store}, poisonNow)
	scans := scanHistoryFiles(context.Background(), src, files, map[string]bool{}, resolver, func(bool) bool { return true }, cache)
	defer scans.stop()
	out := make([]fileScan, len(files))
	for i := range files {
		out[i] = scans.get(i)
	}
	cache.finish(true)
	return out
}

func routedRecords(scans []fileScan) string {
	var b strings.Builder
	for _, s := range scans {
		fmt.Fprintf(&b, "%s|%s|%v;", s.key, s.skip, s.err)
		for _, seg := range s.segs {
			fmt.Fprintf(&b, "%s:%v:%s:%d,", seg.target.Project.EnrollmentID, seg.ok, seg.skipReason, seg.records)
		}
	}
	return b.String()
}

func TestScanCacheSkipsUnchangedFilesAndInvalidatesOnChange(t *testing.T) {
	t.Parallel()
	r := newCacheRig(t)
	first := routedRecords(r.scan(r.src, r.resolver, r.src.files))
	if got := r.src.reads.Load(); got != 3 {
		t.Fatalf("cold scan read %d files, want 3", got)
	}
	if again := routedRecords(r.scan(r.src, r.resolver, r.src.files)); again != first || r.src.reads.Load() != 3 {
		t.Fatalf("warm scan reads=%d routes=%q, want no reads and %q", r.src.reads.Load(), again, first)
	}
	extra := filepath.Join(filepath.Dir(r.src.files[2].Path), "extra.meta")
	writeAged(t, extra, "x", poisonNow.Add(-24*time.Hour))
	r.src.files[2].ExtraPaths = []string{extra}
	writeAged(t, r.src.files[0].Path, "BODY-s-0", poisonNow.Add(-72*time.Hour))
	r.src.files[1].CacheToken = "fork-parent:changed"
	r.scan(r.src, r.resolver, r.src.files)
	if got := r.src.reads.Load(); got != 6 {
		t.Fatalf("after same-size earlier-mtime edit, new extra path and new token: %d reads, want 6", got)
	}
	writeAged(t, extra, "xy", poisonNow.Add(-24*time.Hour))
	r.scan(r.src, r.resolver, r.src.files)
	if got := r.src.reads.Load(); got != 7 {
		t.Fatalf("after an extra path grew: %d reads, want 7", got)
	}
	deselected := routedRecords(r.scan(r.src, r.newResolver(false), r.src.files))
	if r.src.reads.Load() != 7 || !strings.Contains(deselected, "false") || strings.Contains(deselected, "enr-project-a:true") {
		t.Fatalf("cached hits must replay through the live routing state: reads=%d routes=%q", r.src.reads.Load(), deselected)
	}
}

func TestScanCacheNeverServesSkippedOrUncacheableFiles(t *testing.T) {
	t.Parallel()
	r := newCacheRig(t)
	watch := t.TempDir()
	r.src.files[0].WatchDirs = []string{watch}
	r.scan(r.src, r.resolver, r.src.files)
	writeAged(t, filepath.Join(watch, "child.jsonl"), "{}", poisonNow)
	r.scan(r.src, r.resolver, r.src.files)
	if got := r.src.reads.Load(); got != 4 {
		t.Fatalf("a file with an unseen watched child was served from cache: %d reads, want 4", got)
	}
	unc := &uncacheableSource{countingSource: &countingSource{stubHistorySource: r.src.stubHistorySource}}
	r.scan(unc, r.resolver, r.src.files)
	r.scan(unc, r.resolver, r.src.files)
	if got := unc.reads.Load(); got != 6 {
		t.Fatalf("uncacheable source read %d times, want 6", got)
	}
}

func TestScanCacheValidatesStatterSessionsByTokenOnly(t *testing.T) {
	t.Parallel()
	r := newCacheRig(t)
	st := &statterSource{countingSource: r.src}
	files := append([]agents.HistoryFile(nil), r.src.files...)
	for i := range files {
		files[i].Path = filepath.Join(r.stateDir, "shared.db")
		files[i].CacheToken = "tok-" + files[i].SessionID
	}
	r.scan(st, r.resolver, files)
	r.scan(st, r.resolver, files)
	if got := r.src.reads.Load(); got != 3 {
		t.Fatalf("db-backed sessions with unchanged tokens read %d times, want 3", got)
	}
	files[1].CacheToken = "tok-changed"
	r.scan(st, r.resolver, files)
	if got := r.src.reads.Load(); got != 4 {
		t.Fatalf("token change: %d reads, want 4", got)
	}
}

func TestWaveCachePrefetchHonorsVersionWindowAndSource(t *testing.T) {
	t.Parallel()
	r := newCacheRig(t)
	files := r.src.files
	r.scan(r.src, r.resolver, files)
	s := openTestStore(t, r.stateDir)
	if _, err := s.db.Exec("UPDATE scan_cache SET parser_version = ? WHERE session_id = ?", scanCacheParserVersion-1, files[1].SessionID); err != nil {
		t.Fatal(err)
	}
	cache := newScanCache(Options{worktrees: map[string]worktreeOrigin{}, store: s}, poisonNow)
	files[2].OutsideSince = true
	cache.loadWave(t.Context(), files, nil)
	if _, ok := cache.snapshot[scanCacheKey("claude", files[0].SessionID)]; !ok || len(cache.snapshot) != 1 {
		t.Fatalf("expected only the current, eligible row, got %v", cache.snapshot)
	}
	cache.loadWave(t.Context(), files, map[string]bool{SessionKey("claude", files[2].SessionID): true})
	if _, ok := cache.snapshot[scanCacheKey("claude", files[2].SessionID)]; !ok || len(cache.snapshot) != 2 {
		t.Fatalf("missing resumable row: %v", cache.snapshot)
	}
	files[0].RequireParentRoute, files[0].ParentSessionID = true, files[2].SessionID
	cache.loadWave(t.Context(), files, nil)
	if _, ok := cache.snapshot[scanCacheKey("claude", files[2].SessionID)]; !ok {
		t.Fatal("missing out-of-window parent needed for routing")
	}
	other := files[0]
	other.SourceSystem = "codex"
	cache.loadWave(t.Context(), []agents.HistoryFile{other}, nil)
	if cache.snapshot == nil || len(cache.snapshot) != 0 {
		t.Fatalf("wave inherited another source's metadata: %v", cache.snapshot)
	}
	cache.loadWave(t.Context(), make([]agents.HistoryFile, defaultWaveFamilies+1), nil)
	if cache.snapshot != nil {
		t.Fatal("large families must load individual rows")
	}
}

func TestScanCacheStoresNoCredentials(t *testing.T) {
	t.Parallel()
	for raw, want := range map[string]string{
		"https://user:secret@github.com/org-a/repo-a.git?token=abc#frag": "https://github.com/org-a/repo-a",
		"git@github.com:org-a/repo-a.git?token=abc":                      "https://github.com/org-a/repo-a.git",
		"git@github.com:org-a/repo-a.git#frag":                           "https://github.com/org-a/repo-a.git",
		"/srv/repos/local":                                               "",
	} {
		if got := sanitizeCachedRemote(raw); got != want {
			t.Errorf("sanitizeCachedRemote(%q) = %q, want %q", raw, got, want)
		}
	}
	r := newCacheRig(t)
	r.scan(r.src, r.resolver, r.src.files)
	b, err := os.ReadFile(filepath.Join(profileDir(r.stateDir), historyDBName))
	if err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{"secret", "token=abc", "frag"} {
		if strings.Contains(string(b), leak) {
			t.Fatalf("history.db holds %q", leak)
		}
	}
}

func TestDryRunCreatesNoLedgerFiles(t *testing.T) {
	t.Parallel()
	r := newCacheRig(t)
	opts := Options{
		StateDir: r.stateDir, Profile: "default", Account: "acc1", AuthURL: "https://auth.example.com", Version: "test",
		State:   singleProjectRoutingState(poisonNow, "acc1", "org-a", "project-a", "github.com/org-a/repo-a", true, true),
		Sources: []agents.HistorySource{r.src}, Filter: relay.NewContentFilter(nil), Holdings: stubHoldings{},
		Now: func() time.Time { return poisonNow }, DryRun: true, PlanFirst: true,
	}
	if _, err := Upload(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(r.stateDir, Dir)); err == nil {
		t.Fatal("dry run created history state")
	}
	r.scan(r.src, r.resolver, r.src.files)
	reads := r.src.reads.Load()
	if _, err := Upload(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
	if got := r.src.reads.Load() - reads; got != 3 {
		t.Fatalf("dry run over a warm cache read %d files, want only the 3 measurement reads", got)
	}
	assertNoSidecars(t, r.stateDir)
}

func TestScanCacheInvalidatesOnSidecarMutation(t *testing.T) {
	_, srcs := historySources(t)
	drivers := conformanceDrivers()
	for _, src := range srcs {
		drv, ok := drivers[src.Name()]
		if !ok {
			continue
		}
		t.Run(src.Name(), func(t *testing.T) {
			if runtime.GOOS == "windows" {
				t.Skip("mutation walk relies on unix mtimes")
			}
			e := newConfEnv(t, src, drv)
			drv.session(e, "SC", e.repoA)
			st := conformanceRoutingState(e.now)
			cacheDir := t.TempDir()
			scanWith := func(cached bool) string {
				resolver := newCwdResolver(st, "", false, "", "", e.now)
				files := e.discover()
				var cache *scanCache
				var store *Store
				if cached {
					var err error
					if store, err = OpenStoreForUpload(cacheDir, "acc1", "default"); err != nil {
						t.Fatal(err)
					}
					defer func() { _ = store.Close() }()
					cache = newScanCache(Options{worktrees: map[string]worktreeOrigin{}, store: store}, e.now)
				}
				scans := scanHistoryFiles(context.Background(), src, files, map[string]bool{}, resolver, func(bool) bool { return true }, cache)
				defer scans.stop()
				out := make([]fileScan, len(files))
				for i := range files {
					out[i] = scans.get(i)
				}
				cache.finish(false)
				return routedRecords(out)
			}
			if fresh, warm := scanWith(false), scanWith(true); fresh != warm {
				t.Fatalf("cold cache scan %q differs from direct scan %q", warm, fresh)
			}
			for _, path := range mutableFiles(t, e) {
				orig, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				fi, err := os.Stat(path)
				if err != nil {
					t.Fatal(err)
				}
				scanWith(true)
				if err := os.WriteFile(path, orig[:len(orig)/2], fi.Mode().Perm()); err != nil {
					t.Fatal(err)
				}
				earlier := fi.ModTime().Add(-time.Hour)
				if err := os.Chtimes(path, earlier, earlier); err != nil {
					t.Fatal(err)
				}
				if fresh, cached := scanWith(false), scanWith(true); fresh != cached {
					t.Errorf("after truncating %s the cache served %q, a fresh scan gives %q", strings.TrimPrefix(path, e.home), cached, fresh)
				}
				if err := os.WriteFile(path, orig, fi.Mode().Perm()); err != nil {
					t.Fatal(err)
				}
				if err := os.Chtimes(path, fi.ModTime(), fi.ModTime()); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func mutableFiles(t *testing.T, e *confEnv) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(e.home, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (d.Name() == ".git" || path == e.repoA || path == e.repoB || path == e.repoC) {
			return filepath.SkipDir
		}
		if d.Type().IsRegular() {
			out = append(out, path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestScanCacheReplansCodexFileChangeFromVersionFive(t *testing.T) {
	r := newCacheRig(t)
	src := codexRoutingEnv(t).src
	file := r.src.files[0]
	file.SourceSystem = "codex"
	file.SessionID = confUUID("codex", "cached-patch", 1)
	body := fmt.Sprintf(`{"type":"session_meta","payload":{"id":%q,"cwd":%q}}
{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"FileChange","id":"patch","status":"completed","changes":{"note.txt":{"type":"add"}}}}}
`, file.SessionID, r.repo)
	writeAged(t, file.Path, body, file.ModTime)
	files := []agents.HistoryFile{file}
	r.scan(src, r.resolver, files)
	s, err := OpenStoreForUpload(r.stateDir, "acc1", "default")
	if err != nil {
		t.Fatal(err)
	}
	res, err := s.db.Exec("UPDATE scan_cache SET parser_version=5, segments_json='[]' WHERE source_system='codex' AND session_id=?", file.SessionID)
	_ = s.Close()
	if err != nil {
		t.Fatal(err)
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		t.Fatalf("cached %d rows: %v", n, err)
	}
	scans := r.scan(src, r.newResolver(true), files)
	if segs := scans[0].segs; len(segs) != 1 || !segs[0].ok || segs[0].records != 2 {
		t.Fatalf("missing patch plan: %s", routedRecords(scans))
	}
}
