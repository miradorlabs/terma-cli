package history

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/account/api"
	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/sendas"
)

func personalHistoryState(now time.Time) routing.State {
	st := twoOrgState(now, true)
	st.Projects = st.Projects[2:]
	st.Account, st.Profile = "0123456789abcdef", "default"
	return st
}

func goneFolder(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(dir, "gone", "nested")
}

func TestPersonalMissingCwdNeedsOneActiveUnrestrictedUserProject(t *testing.T) {
	now := time.Now()
	seg := agents.HistorySegment{SourceSystem: "claude", SessionID: "s", Cwd: goneFolder(t)}
	for _, tc := range []struct {
		name   string
		change func(*routing.State)
	}{
		{"none", func(st *routing.State) { st.Projects = nil }},
		{"multiple", func(st *routing.State) { st.Projects = twoOrgState(now, true).Projects }},
		{"work", func(st *routing.State) { st.Projects[0].Personal = false }},
		{"restricted", func(st *routing.State) { st.Projects[0].Policy.Mode = config.ModeRepo }},
		{"nothing", func(st *routing.State) { st.Projects[0].Policy.CollectsNothing = true }},
		{"unset", func(st *routing.State) { st.Projects[0].Policy.Unset = true }},
		{"expired", func(st *routing.State) { st.Projects[0].Policy.FetchedAt = now.Add(-8 * 24 * time.Hour) }},
		{"sign-in", func(st *routing.State) { st.Projects[0].SignInNeeded = true }},
		{"suspended", func(st *routing.State) { st.Projects[0].Refusals = 1 }},
		{"no account", func(st *routing.State) { st.Account = "" }},
		{"invalid account", func(st *routing.State) { st.Account = "invalid" }},
		{"no person", func(st *routing.State) { st.Account = sendas.NoPersonLane }},
		{"server key", func(*routing.State) {}},
		{"environment", func(st *routing.State) { st.Projects[0].AuthURL = "https://other.example.com" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := personalHistoryState(now)
			tc.change(&st)
			r := newCwdResolver(st, "https://auth.example.com", tc.name == "server key", "project-p", "https://auth.example.com", now)
			if _, ok, _ := r.resolve(t.Context(), seg); ok {
				t.Fatal("accepted a missing cwd")
			}
		})
	}
}

func TestPersonalMissingCwdRejectsInvalidPathsAndRepositoryEvidence(t *testing.T) {
	now := time.Now()
	r := newCwdResolver(personalHistoryState(now), "", false, "", "", now)
	cwd := goneFolder(t)
	base := filepath.Dir(filepath.Dir(cwd))
	file := filepath.Join(base, "file")
	writeOldFile(t, file, now)
	reject := func(seg agents.HistorySegment) {
		t.Helper()
		if _, ok, _ := r.resolve(t.Context(), seg); ok {
			t.Fatalf("unexpectedly admitted %+v", seg)
		}
	}
	for _, path := range []string{"", "relative", cwd + " ", cwd + "/../dir", cwd + "//dir", file, filepath.Join(file, "dir"), cwd + "\x00"} {
		reject(agents.HistorySegment{Cwd: path})
	}
	reject(agents.HistorySegment{Cwd: cwd, UnverifiedRepo: true})
	reject(agents.HistorySegment{Cwd: cwd, ExpectedOutsideGit: true})
	reject(agents.HistorySegment{Cwd: cwd, FallbackRepoURL: "/local"})
	seg := agents.HistorySegment{Cwd: cwd, FallbackBranch: "branch"}
	target, ok, _ := r.resolve(t.Context(), seg)
	if !ok || target.Location.Kind != routing.Unknown || target.Checkout.Origin != "" || target.Checkout.Branch != "" {
		t.Fatalf("unplaced directory: %+v", target)
	}
	seg.FallbackRepoURL = "https://github.com/org-a/app"
	if target, ok, _ := r.resolve(t.Context(), seg); !ok || target.Location.Kind != routing.Repository || target.Checkout.Origin != "github.com/org-a/app" {
		t.Fatalf("lost recorded origin: %+v", target)
	}
	if err := os.Symlink(filepath.Join(base, "missing"), filepath.Dir(cwd)); err != nil {
		t.Skip(err)
	}
	reject(agents.HistorySegment{Cwd: filepath.Dir(cwd)})
	reject(agents.HistorySegment{Cwd: cwd, FallbackBranch: "branch"})
}

func TestPersonalMissingCwdRespectsWorktreeEvidence(t *testing.T) {
	db, cwd, _ := missingWorktree(t)
	now := time.Now()
	r := newCwdResolver(personalHistoryState(now), "", false, "", "", now)
	check := func(path string, want routing.LocationKind) {
		t.Helper()
		seg := agents.HistorySegment{SourceSystem: "claude", SessionID: "s-0", Cwd: path}
		target, ok, _ := r.resolve(t.Context(), seg)
		if ok != (want != "") || ok && target.Location.Kind != want {
			t.Fatalf("resolved %s as %v, %v, want %q", path, target.Location, ok, want)
		}
	}
	nested := filepath.Join(cwd, "other")
	check(cwd, "")
	r.worktrees = map[string]worktreeOrigin{}
	check(cwd, "")
	check(nested, "")
	r.worktrees = withWitness(cwd)
	check(cwd, routing.Repository)
	check(nested, routing.Unknown)
	r.worktrees[worktreeKey(cwd)] = worktreeOrigin{}
	check(cwd, "")
	check(nested, "")
	r.worktrees = map[string]worktreeOrigin{}
	if _, err := db.Exec("UPDATE orchestration_v2_projection_threads SET deleted_at='gone'"); err != nil {
		t.Fatal(err)
	}
	check(cwd, "")
	check(nested, "")
	r.worktrees = withWitness(cwd)
	check(cwd, "")
	if _, err := db.Exec(`
		INSERT INTO orchestration_v2_projection_threads SELECT 'dead','other',payload_json,'gone' FROM orchestration_v2_projection_threads;
		INSERT INTO orchestration_v2_projection_provider_threads SELECT 'dead','grok',payload_json FROM orchestration_v2_projection_provider_threads WHERE provider='codex';
		UPDATE orchestration_v2_projection_threads SET deleted_at=NULL WHERE thread_id='thread';
	`); err != nil {
		t.Fatal(err)
	}
	check(cwd, routing.Repository)
	r.worktrees = map[string]worktreeOrigin{}
	if _, err := db.Exec("DELETE FROM orchestration_v2_projection_provider_threads WHERE provider='codex'"); err != nil {
		t.Fatal(err)
	}
	check(cwd, "")
	check(nested, "")
	if _, err := db.Exec("DELETE FROM orchestration_v2_projection_provider_threads WHERE provider='grok'"); err != nil {
		t.Fatal(err)
	}
	check(cwd, routing.Unknown)
	check(nested, routing.Unknown)
	if _, err := db.Exec("INSERT INTO orchestration_v2_projection_threads SELECT 'new','different',payload_json,NULL FROM orchestration_v2_projection_threads"); err != nil {
		t.Fatal(err)
	}
	check(cwd, "")
	check(nested, "")
	if _, err := db.Exec("DROP TABLE orchestration_v2_projection_threads"); err != nil {
		t.Fatal(err)
	}
	check(cwd, "")
}

func missingUploadOptions(t *testing.T, srv *httptest.Server) (Options, *countingSource) {
	t.Helper()
	now := time.Now()
	old := now.Add(-3 * time.Hour)
	path := filepath.Join(t.TempDir(), "file")
	writeOldFile(t, path, now)
	src := &countingSource{stubHistorySource: &stubHistorySource{
		source: "claude", files: []agents.HistoryFile{{SourceSystem: "claude", SessionID: "s", ModTime: old, Path: path}},
		segments: map[string][]agents.HistorySegment{"s": {makeNativeSegment("claude", "s", goneFolder(t), "MISSING", old)}},
	}}
	opts := uploadOpts(t.TempDir(), personalHistoryState(now), srv, now, src)
	opts.Account = opts.State.Account
	opts.Transport.SignIn = &fakeSignIn{account: opts.Account, tokens: []string{"tok"}}
	return opts, src
}

func TestPersonalMissingCwdColdCachedAndDryRun(t *testing.T) {
	srv, received := captureServer(t)
	opts, src := missingUploadOptions(t, srv)
	src.segments["s"][0].FallbackBranch = "not-a-proof"
	src.segments["s"] = append(src.segments["s"], makeNativeSegment("claude", "s", "", "NO_CWD", opts.Now().Add(-3*time.Hour)))
	held := NewHeldSet()
	held.Add("claude", "s")
	opts.Holdings = stubHoldings{heldByProject: map[string]HeldSet{"project-p": held}}
	sum, err := Upload(t.Context(), opts)
	if err != nil || sum.SkippedSessions[SkipAlreadyHeld] != 1 || len(received()) != 0 {
		t.Fatalf("cold: %+v, %v", sum, err)
	}
	opts.Holdings = stubHoldings{}
	opts.DryRun = true
	sum, err = Upload(t.Context(), opts)
	if err != nil || len(sum.Planned) != 1 || sum.Planned[0].Records != 1 || sum.SkippedSegments[SkipNoCwd] != 1 || len(received()) != 0 {
		t.Fatalf("dry: %+v, %v", sum, err)
	}
	opts.PlanFirst, opts.DryRun = true, false
	sum, err = Upload(t.Context(), opts)
	if err != nil || sum.SentRecords != 1 || sum.SentSessions != 1 || sum.SkippedSegments[SkipNoCwd] != 1 || len(received()) != 1 {
		t.Fatalf("warm: %+v, %v", sum, err)
	}
	checkSent(t, received()["project-p"], []string{"MISSING"}, []string{"NO_CWD", "not-a-proof", semconv.VCSRepositoryURLFullKey, semconv.VCSRepositoryNameKey, semconv.TermaRepositoryRootKey})
	sum, err = Upload(t.Context(), opts)
	if err != nil || sum.SentSessions != 0 || sum.SkippedSessions[SkipAlreadyDone] != 1 {
		t.Fatalf("restart: %+v, %v", sum, err)
	}
}

func TestPersonalMissingCwdCachedInvalidRemoteNeverReachesHoldings(t *testing.T) {
	srv, received := captureServer(t)
	opts, src := missingUploadOptions(t, srv)
	src.segments["s"][0].FallbackRepoURL = "/local"
	calls := map[string][]string{}
	opts.Holdings = stubHoldings{mu: &sync.Mutex{}, calls: &calls}
	for range 2 {
		sum, err := Upload(t.Context(), opts)
		if err != nil || sum.SkippedSegments[SkipMissingCwd] != 1 || len(calls) != 0 || len(received()) != 0 {
			t.Fatalf("invalid cached remote: %+v, %v", sum, err)
		}
	}
}

func TestPersonalMissingCwdCannotGainEligibilityAfterDiscovery(t *testing.T) {
	srv, received := captureServer(t)
	opts, src := missingUploadOptions(t, srv)
	src.segments["s"] = append(src.segments["s"], makeNativeSegment("claude", "s", t.TempDir(), "PRESENT", opts.Now().Add(-3*time.Hour)))
	st := opts.State
	opts.State.Projects = twoOrgState(opts.Now(), true).Projects
	opts.ReloadState = func() (routing.State, error) { return st, nil }
	sum, err := Upload(t.Context(), opts)
	if err != nil || sum.SentRecords != 1 || sum.SkippedSegments[SkipMissingCwd] != 1 {
		t.Fatalf("selection changed: %+v, %v", sum, err)
	}
	checkSent(t, received()["project-p"], []string{"PRESENT"}, []string{"MISSING"})
}

func TestPersonalMissingCwdRechecksOnRetry(t *testing.T) {
	for _, tc := range []string{"project added", "directory restored", "cancel"} {
		t.Run(tc, func(t *testing.T) {
			var posts atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if posts.Add(1) == 1 {
					w.Header().Set("Retry-After", "1")
					w.WriteHeader(http.StatusTooManyRequests)
				}
			}))
			defer srv.Close()
			opts, src := missingUploadOptions(t, srv)
			st := opts.State
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			opts.ReloadState = func() (routing.State, error) { return st, nil }
			opts.Transport.Sleep = func(ctx context.Context, _ time.Duration) error {
				switch tc {
				case "project added":
					st.Projects = twoOrgState(opts.Now(), true).Projects
				case "directory restored":
					return os.MkdirAll(src.segments["s"][0].Cwd, 0o700)
				case "cancel":
					cancel()
				}
				return ctx.Err()
			}
			sum, err := Upload(ctx, opts)
			if posts.Load() != 1 || sum.SentSessions != 0 || (err != nil) != (tc == "cancel") {
				t.Fatalf("posts=%d, %+v, %v", posts.Load(), sum, err)
			}
		})
	}
}

func TestPersonalMissingCwdSkipsLaterConflictingWitness(t *testing.T) {
	for _, provider := range []string{"codex", "grok"} {
		t.Run(provider, func(t *testing.T) {
			db, cwd, _ := missingWorktree(t)
			if _, err := db.Exec("UPDATE orchestration_v2_projection_provider_threads SET provider=? WHERE provider='codex'", provider); err != nil {
				t.Fatal(err)
			}
			srv, received := captureServer(t)
			opts, _ := missingUploadOptions(t, srv)
			now := opts.Now()
			dir := t.TempDir()
			claude := sessionsSource("claude", cwd, now, agents.HistoryFile{SessionID: "s-0", Path: filepath.Join(dir, "s-0"), ModTime: now.Add(-2 * time.Hour)})
			writeOldFile(t, claude.files[0].Path, now)
			for i := range defaultWaveFamilies {
				claude.files = append(claude.files, agents.HistoryFile{SourceSystem: "claude", SessionID: fmt.Sprintf("active-%d", i), ModTime: now.Add(-3 * time.Hour), Active: true})
			}
			witness := sessionsSource(provider, cwd, now, agents.HistoryFile{SessionID: "witness", Path: filepath.Join(dir, "witness"), ModTime: now.Add(-4 * time.Hour)})
			writeOldFile(t, witness.files[0].Path, now)
			witness.segments["witness"][0].FallbackRepoURL = "https://github.com/org-b/app"
			opts.Sources = []agents.HistorySource{claude, witness}
			held := NewHeldSet()
			held.Add(provider, "witness")
			opts.Holdings = stubHoldings{heldByProject: map[string]HeldSet{"project-p": held}}
			for _, planFirst := range []bool{false, false, true} {
				opts.PlanFirst = planFirst
				sum, err := Upload(t.Context(), opts)
				if err != nil || len(received()) != 0 || sum.SkippedSessions[SkipAlreadyHeld] != 1 || sum.SkippedSegments[SkipMissingCwd] != 1 {
					t.Fatalf("cold or warm worktree: %+v, %v", sum, err)
				}
			}
		})
	}
}

func TestPersonalMissingCwdChecksHoldingsAttempts(t *testing.T) {
	for _, tc := range []string{"before lookup", "before post", "parent batch", "policy before post", "throttle", "legacy", "legacy retry"} {
		t.Run(tc, func(t *testing.T) {
			srv, received := captureServer(t)
			opts, src := missingUploadOptions(t, srv)
			st := opts.State
			opts.ReloadState = func() (routing.State, error) { return st, nil }
			restore := func() {
				if err := os.MkdirAll(src.segments["s"][0].Cwd, 0o700); err != nil {
					t.Error(err)
				}
			}
			var lookups atomic.Int32
			hsrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				lookups.Add(1)
				switch {
				case tc == "legacy":
					restore()
					w.WriteHeader(http.StatusNotFound)
				case tc == "legacy retry" && r.Method == http.MethodPost:
					w.WriteHeader(http.StatusNotFound)
				default:
					w.Header().Set("Retry-After", "1")
					w.WriteHeader(http.StatusTooManyRequests)
				}
			}))
			defer hsrv.Close()
			opts.Progress = func(ev ProgressEvent) {
				if tc == "before lookup" && ev.Kind == ProgressHoldings {
					restore()
				}
			}
			clients := 0
			checker := &APIHoldingsChecker{
				ClientFor: func(id string) (*api.Client, error) {
					clients++
					switch tc {
					case "before post":
						restore()
					case "policy before post":
						st.Projects = twoOrgState(opts.Now(), true).Projects
					}
					return historyAPIClient(hsrv)(id)
				},
				Sleep: func(context.Context, time.Duration) error { restore(); return nil },
			}
			opts.Holdings = checker
			if tc == "parent batch" {
				src.files[0].ParentSessionID = "parent"
				opts.Holdings = holdingsFunc(func(ctx context.Context, project routing.Project, ids []string) (HeldSet, error) {
					if len(ids) != 2 || ids[1] != "parent" {
						t.Errorf("unexpected holdings ids %v", ids)
					}
					restore()
					return checker.Check(ctx, project, []string{"parent"})
				})
			}
			sum, err := Upload(t.Context(), opts)
			want := map[string]int32{"throttle": 1, "legacy": 1, "legacy retry": 2}[tc]
			if err != nil || len(received()) != 0 || lookups.Load() != want || tc == "before lookup" && clients != 0 || sum.SkippedSessions[SkipPolicyChanged] != 1 {
				t.Fatalf("clients=%d, lookups=%d want %d, %+v %v", clients, lookups.Load(), want, sum, err)
			}
		})
	}
}
