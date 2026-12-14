package history

import (
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/account/api"
	"github.com/miradorlabs/terma-cli/internal/agents"
)

var promptMarker = regexp.MustCompile(`PROMPT_[a-z]+(?:-[a-z]+)?`)

func orderServer(t *testing.T) (*httptest.Server, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var order []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.Header.Get("Content-Encoding") == "gzip" {
			if zr, err := gzip.NewReader(bytes.NewReader(body)); err == nil {
				body, _ = io.ReadAll(zr)
			}
		}
		mu.Lock()
		for _, m := range promptMarker.FindAllString(string(body), -1) {
			if len(order) == 0 || order[len(order)-1] != m {
				order = append(order, m)
			}
		}
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	return srv, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(order)
	}
}

func sessionsSource(name, repo string, now time.Time, files ...agents.HistoryFile) *stubHistorySource {
	src := &stubHistorySource{source: name, segments: map[string][]agents.HistorySegment{}}
	for _, f := range files {
		f.SourceSystem = name
		src.files = append(src.files, f)
		src.segments[f.SessionID] = []agents.HistorySegment{makeNativeSegment(name, f.SessionID, repo, "PROMPT_"+f.SessionID, f.ModTime)}
	}
	return src
}

func TestFamiliesSortNewestFirstAcrossAgentsAndStayWhole(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	old := sessionsSource("claude", "", now,
		agents.HistoryFile{SessionID: "old-parent", ModTime: now.Add(-900 * time.Hour)},
		agents.HistoryFile{SessionID: "old-child", ParentSessionID: "old-parent", ModTime: now.Add(-800 * time.Hour)},
		agents.HistoryFile{SessionID: "old-oneway", ParentSessionID: "old-child", OneWayParent: true, ModTime: now.Add(-700 * time.Hour)},
		agents.HistoryFile{SessionID: "lone", ModTime: now.Add(-10 * time.Hour)},
	)
	recent := sessionsSource("codex", "", now,
		agents.HistoryFile{SessionID: "new", ModTime: now.Add(-2 * time.Hour)},
		agents.HistoryFile{SessionID: "mid", ModTime: now.Add(-50 * time.Hour)},
	)
	fams := buildFamilies([]discoveredSource{{src: old, files: old.files}, {src: recent, files: recent.files}}, nil)
	var got []string
	for _, f := range fams {
		var ids []string
		for _, file := range f.files {
			ids = append(ids, file.SessionID)
		}
		got = append(got, f.src.SourceSystem()+":"+strings.Join(ids, "+"))
	}
	want := []string{"codex:new", "claude:lone", "codex:mid", "claude:old-parent+old-child+old-oneway"}
	if !slices.Equal(got, want) {
		t.Fatalf("families = %v, want %v", got, want)
	}
	waves := sliceWaves(fams, 1, 0)
	if len(waves) != 4 || len(waves[3]) != 1 || len(waves[3][0].files) != 3 {
		t.Fatalf("waves = %d, want each family whole in its own wave", len(waves))
	}
}

func TestWavesKeepAThousandChildFamilyInOneWave(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	files := []agents.HistoryFile{{SourceSystem: "claude", SessionID: "root", ModTime: now.Add(-time.Hour)}}
	for i := range 1000 {
		files = append(files, agents.HistoryFile{SourceSystem: "claude", SessionID: fmt.Sprintf("child-%04d", i), ParentSessionID: "root", ModTime: now.Add(-time.Duration(i+2) * time.Hour)})
	}
	for i := range 300 {
		files = append(files, agents.HistoryFile{SourceSystem: "claude", SessionID: fmt.Sprintf("solo-%04d", i), ModTime: now.Add(-time.Duration(i+2) * time.Minute)})
	}
	src := &stubHistorySource{source: "claude", files: files}
	waves := sliceWaves(buildFamilies([]discoveredSource{{src: src, files: files}}, nil), defaultWaveFamilies, waveSourceByteSoftCap)
	if len(waves) != 2 || len(waves[0]) != defaultWaveFamilies {
		t.Fatalf("waves = %d (first %d families), want 250 then the rest", len(waves), len(waves[0]))
	}
	total := 0
	for _, w := range waves {
		for _, f := range w {
			if f.minID == "child-0000" && len(f.files) != 1001 {
				t.Fatalf("root family split: %d files", len(f.files))
			}
			total += len(f.files)
		}
	}
	if total != len(files) {
		t.Fatalf("waves hold %d files, want %d", total, len(files))
	}
}

func TestUploadSendsTheNewestSessionsFirstAcrossAgents(t *testing.T) {
	t.Parallel()
	repo := initTestGitRepo(t, "https://github.com/org-a/repo-a.git")
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	old := sessionsSource("claude", repo, now,
		agents.HistoryFile{SessionID: "c-old", ModTime: now.Add(-400 * 24 * time.Hour)},
		agents.HistoryFile{SessionID: "c-mid", ModTime: now.Add(-20 * 24 * time.Hour)},
	)
	recent := sessionsSource("codex", repo, now,
		agents.HistoryFile{SessionID: "x-new", ModTime: now.Add(-3 * time.Hour)},
		agents.HistoryFile{SessionID: "x-older", ModTime: now.Add(-200 * 24 * time.Hour)},
	)
	srv, order := orderServer(t)
	sum, err := Upload(context.Background(), uploadOpts(t.TempDir(), singleProjectRoutingState(now, "acc1", "org-a", "project-a", "github.com/org-a/repo-a", true, true), srv, now, old, recent))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"PROMPT_x-new", "PROMPT_c-mid", "PROMPT_x-older", "PROMPT_c-old"}
	if got := order(); sum.SentSessions != 4 || !slices.Equal(got, want) {
		t.Fatalf("sent %d in order %v, want %v", sum.SentSessions, got, want)
	}
}

func TestSplitDeferredResumeFollowsGrandchildren(t *testing.T) {
	t.Parallel()
	plan := func(id, parent string) *routeSessionPlan {
		return &routeSessionPlan{key: SessionKey("claude", id), file: agents.HistoryFile{SourceSystem: "claude", SessionID: id, ParentSessionID: parent}}
	}
	p, c, g, lone, other := plan("p", ""), plan("c", "p"), plan("g", "c"), plan("lone", ""), plan("o", "done-parent")
	donep := plan("done-parent", "")
	b := &routeBucket{sessions: map[string]*routeSessionPlan{}}
	for _, sp := range []*routeSessionPlan{p, c, g, lone, other, donep} {
		b.sessions[sp.key] = sp
	}
	independent, deferred := splitDeferredResume(b, []*routeSessionPlan{c, g, lone, other}, []*routeSessionPlan{p})
	if len(deferred) != 2 || deferred[0] != c || deferred[1] != g || len(independent) != 2 {
		t.Fatalf("independent=%d deferred=%d, want c and g deferred behind p", len(independent), len(deferred))
	}
	independent, deferred = splitDeferredResume(b, []*routeSessionPlan{c, g}, nil)
	if len(independent) != 2 || deferred != nil {
		t.Fatal("with no candidates nothing waits")
	}
}

func seedResumingFamily(t *testing.T, stateDir string, now time.Time) {
	t.Helper()
	st := NewRouteState("acc1", "default", "enr-project-a", "project-a")
	st.MarkInProgress("claude", "c", now.Add(-time.Hour), 1, 10, now.Add(-30*time.Hour))
	st.MarkInProgress("claude", "g", now.Add(-time.Hour), 1, 10, now.Add(-30*time.Hour))
	if err := SaveState(stateDir, st); err != nil {
		t.Fatal(err)
	}
}

func resumingFamilySource(repo string, now time.Time) *stubHistorySource {
	return sessionsSource("claude", repo, now,
		agents.HistoryFile{SessionID: "p", ModTime: now.Add(-30 * time.Hour)},
		agents.HistoryFile{SessionID: "c", ParentSessionID: "p", ModTime: now.Add(-30 * time.Hour)},
		agents.HistoryFile{SessionID: "g", ParentSessionID: "c", ModTime: now.Add(-30 * time.Hour)},
	)
}

func TestDeferredResumeUploadsAfterItsNewParent(t *testing.T) {
	t.Parallel()
	repo := initTestGitRepo(t, "https://github.com/org-a/repo-a.git")
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	stateDir := t.TempDir()
	seedResumingFamily(t, stateDir, now)
	srv, order := orderServer(t)
	held := NewHeldSet()
	held.Add("claude", "c")
	opts := uploadOpts(stateDir, singleProjectRoutingState(now, "acc1", "org-a", "project-a", "github.com/org-a/repo-a", true, true), srv, now, resumingFamilySource(repo, now))
	opts.Holdings = stubHoldings{heldByProject: map[string]HeldSet{"project-a": held}}
	sum, err := Upload(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if got := order(); sum.SentSessions != 3 || !slices.Equal(got, []string{"PROMPT_p", "PROMPT_c", "PROMPT_g"}) {
		t.Fatalf("sent %d in order %v skipped=%v, want the new parent first and the partly held child still finished", sum.SentSessions, got, sum.SkippedSessions)
	}
}

func TestDeferredResumeIsNotUploadedWhenHoldingsStop(t *testing.T) {
	t.Parallel()
	repo := initTestGitRepo(t, "https://github.com/org-a/repo-a.git")
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	for name, tc := range map[string]struct {
		err       error
		skip      string
		retryable bool
	}{
		"holdings_503":   {&api.Error{StatusCode: http.StatusServiceUnavailable, Message: "busy"}, SkipHoldingsFailed, true},
		"holdings_400":   {&api.Error{StatusCode: http.StatusBadRequest, Message: "bad"}, SkipHoldingsFailed, false},
		"org_not_access": {&api.Error{StatusCode: http.StatusForbidden, Reason: api.ReasonOrgNotAccessible, Message: "gone"}, SkipOrgAccessLost, false},
	} {
		t.Run(name, func(t *testing.T) {
			stateDir := t.TempDir()
			seedResumingFamily(t, stateDir, now)
			srv, order := orderServer(t)
			opts := uploadOpts(stateDir, singleProjectRoutingState(now, "acc1", "org-a", "project-a", "github.com/org-a/repo-a", true, true), srv, now, resumingFamilySource(repo, now))
			opts.Holdings = stubHoldings{errByProject: map[string]error{"project-a": tc.err}}
			sum, err := Upload(context.Background(), opts)
			if err != nil {
				t.Fatal(err)
			}
			if got := order(); len(got) != 0 {
				t.Fatalf("sent %v, want nothing after the holdings stop", got)
			}
			if sum.SkippedSessions[tc.skip] != 3 || len(sum.ProjectIssues) != 1 || sum.ProjectIssues[0].Skipped != 3 || sum.ProjectIssues[0].Retryable != tc.retryable {
				t.Fatalf("skipped=%v issues=%+v, want 3 %s (retryable=%v)", sum.SkippedSessions, sum.ProjectIssues, tc.skip, tc.retryable)
			}
		})
	}
}

func TestLaterWavesMergeIntoTheStoppedRoutesIssue(t *testing.T) {
	t.Parallel()
	repo := initTestGitRepo(t, "https://github.com/org-a/repo-a.git")
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	stateDir := t.TempDir()
	src := numberedSessions(repo, defaultWaveFamilies+12, now)
	st := NewRouteState("acc1", "default", "enr-project-a", "project-a")
	st.MarkDone("claude", "s-260", now, 1, 1)
	if err := SaveState(stateDir, st); err != nil {
		t.Fatal(err)
	}
	srv, order := orderServer(t)
	opts := uploadOpts(stateDir, singleProjectRoutingState(now, "acc1", "org-a", "project-a", "github.com/org-a/repo-a", true, true), srv, now, src)
	opts.Holdings = stubHoldings{errByProject: map[string]error{"project-a": &api.Error{StatusCode: http.StatusBadGateway, Message: "down"}}}
	sum, err := Upload(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if len(order()) != 0 {
		t.Fatal("nothing should be sent")
	}
	total := defaultWaveFamilies + 12
	if len(sum.ProjectIssues) != 1 || sum.ProjectIssues[0].Skipped != total-1 || sum.SkippedSessions[SkipHoldingsFailed] != total-1 || sum.SkippedSessions[SkipAlreadyDone] != 1 {
		t.Fatalf("issues=%+v skipped=%v, want one issue covering both waves and the done session counted", sum.ProjectIssues, sum.SkippedSessions)
	}
	if len(sum.Planned) != 1 || sum.Planned[0].Sessions != total-1 {
		t.Fatalf("planned = %+v, want one merged entry of %d sessions", sum.Planned, total-1)
	}
}

type brokenRootSource struct{ *stubHistorySource }

func (brokenRootSource) DiscoverHistory(context.Context, agents.HistoryDiscoverOptions) ([]agents.HistoryFile, error) {
	return nil, fmt.Errorf("open /home/u/.broken: permission denied")
}

func TestUnreadableHistoryRootDoesNotStopOtherAgents(t *testing.T) {
	t.Parallel()
	repo := initTestGitRepo(t, "https://github.com/org-a/repo-a.git")
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	broken := brokenRootSource{&stubHistorySource{source: "grok"}}
	good := sessionsSource("claude", repo, now,
		agents.HistoryFile{SessionID: "ok", ModTime: now.Add(-5 * time.Hour)},
		agents.HistoryFile{SessionID: "busy", ModTime: now.Add(-5 * time.Hour), Active: true},
	)
	srv, order := orderServer(t)
	for _, planFirst := range []bool{false, true} {
		opts := uploadOpts(t.TempDir(), singleProjectRoutingState(now, "acc1", "org-a", "project-a", "github.com/org-a/repo-a", true, true), srv, now, broken, good)
		opts.PlanFirst = planFirst
		sum, err := Upload(context.Background(), opts)
		if err != nil {
			t.Fatalf("planFirst=%v: %v", planFirst, err)
		}
		if sum.SentSessions != 1 || sum.UnreadableRoots != 1 || sum.SkippedSessions[SkipUnreadable] != 1 || len(sum.Unreadable) != 1 {
			t.Fatalf("planFirst=%v: sum=%+v, want ok sent and the broken root recorded", planFirst, sum)
		}
		want := []DeferredItem{{Kind: SkipActive, SourceSystem: "claude", ID: "busy"}, {Kind: DeferredUnreadableRoot, SourceSystem: "grok", ID: "grok"}}
		if !slices.Equal(sum.DeferredItems, want) {
			t.Fatalf("planFirst=%v: deferred = %+v, want %+v", planFirst, sum.DeferredItems, want)
		}
	}
	if got := order(); !slices.Equal(got, []string{"PROMPT_ok"}) {
		t.Fatalf("order = %v", got)
	}
}

func TestBlockedProjectSegmentsAreRetryableInRollingMode(t *testing.T) {
	t.Parallel()
	repoA := initTestGitRepo(t, "https://github.com/org-a/app.git")
	repoB := initTestGitRepo(t, "https://github.com/org-b/secret.git")
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	src := &stubHistorySource{
		source: "claude",
		files:  []agents.HistoryFile{{SourceSystem: "claude", SessionID: "s-secret", ModTime: now.Add(-3 * time.Hour)}, {SourceSystem: "claude", SessionID: "s-app", ModTime: now.Add(-3 * time.Hour)}},
		segments: map[string][]agents.HistorySegment{
			"s-app":    {makeNativeSegment("claude", "s-app", repoA, "IN_APP", now.Add(-4*time.Hour))},
			"s-secret": {makeNativeSegment("claude", "s-secret", repoB, "IN_SECRET", now.Add(-4*time.Hour))},
		},
	}
	srv, _ := captureServer(t)
	sum, err := Upload(context.Background(), uploadOpts(t.TempDir(), blockedProjectState(now, 1), srv, now, src))
	if err != nil {
		t.Fatal(err)
	}
	if sum.RetryableDiscoveryBlocked != 1 || len(sum.DeferredItems) != 1 || sum.DeferredItems[0].Kind != DeferredDiscoveryBlocked {
		t.Fatalf("blocked=%d deferred=%+v, want the suspended project's segment queued for a retry", sum.RetryableDiscoveryBlocked, sum.DeferredItems)
	}
}
