package history

import (
	"context"
	"fmt"
	"net/http/httptest"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/routing"
)

type countedTree struct {
	agents.HistorySource
	agents.HistoryLogWitness
	historyRoots
	discoveries, files atomic.Int64
}

func (s *countedTree) DiscoverHistory(ctx context.Context, opts agents.HistoryDiscoverOptions) ([]agents.HistoryFile, error) {
	files, err := s.HistorySource.DiscoverHistory(ctx, opts)
	s.discoveries.Add(1)
	s.files.Add(int64(len(files)))
	return files, err
}

func TestReviewTreeDiscovery(t *testing.T) {
	_, sources := historySources(t)
	for _, src := range sources {
		if src.Name() != "codex" {
			continue
		}
		for _, n := range []int{1, 8, 32, 64} {
			t.Run(fmt.Sprint(n), func(t *testing.T) {
				d := conformanceDrivers()[src.Name()]
				e := newConfEnv(t, src, d)
				var parent string
				for i := range n {
					parent = d.session(e, fmt.Sprint(i), e.repoA).id
				}
				c := new(reviewCapture)
				srv := httptest.NewServer(c)
				defer srv.Close()
				st := singleProjectRoutingState(e.now, "acc1", "org-a", "project-a", "github.com/org-a/app", true, true)
				st.Profile = "default"
				wrapped := &countedTree{HistorySource: src, HistoryLogWitness: src.(agents.HistoryLogWitness), historyRoots: src.(historyRoots)}
				o := uploadOpts(e.stateDir, st, srv, e.now, wrapped)
				o.ReviewUploads = true
				o.ConsentFor = selectedAgents(src.Name())
				o.Filter = confFilter()
				o.UserIDFor = func(routing.Project, string) string { return "person" }
				if n == 1 || n == 32 {
					o.Progress = func(ev ProgressEvent) {
						if ev.Kind == ProgressPlan {
							if n == 32 {
								d.session(e, "unrelated", e.repoA)
								return
							}
							child := confUUID("codex", "late", 2)
							source := map[string]any{"subagent": map[string]any{"thread_spawn": map[string]any{"parent_thread_id": parent, "depth": 1}}}
							newCodexConfRollout(e).meta(child, e.repoA, source).turn("child", e.repoA).user("new").reply("late").usage(9).done("child").write(e, child)
						}
					}
				}
				sum, err := Upload(t.Context(), o)
				if err != nil || sum.SentSessions != n || len(c.ends) != 1 {
					t.Fatal(sum, err, c.ends)
				}
				t.Logf("sessions=%d discoveries=%d metadata files=%d", n, wrapped.discoveries.Load(), wrapped.files.Load())
				if n == 1 {
					requireClose(t, o, c, 1, 0, 0, 0, 1)
				} else {
					requireClose(t, o, c, uint32(n), uint32(n))
					want := int64(1)
					if n == 32 {
						want = 2
					}
					if runtime.GOOS == "linux" && wrapped.discoveries.Load() != want {
						t.Fatal("repeated whole-tree discovery")
					}
				}
			})
		}
		return
	}
	t.Fatal("source not registered")
}

type countingSignIn struct {
	*fakeSignIn
	calls atomic.Int64
}

func (s *countingSignIn) Token(ctx context.Context, account string) (string, error) {
	s.calls.Add(1)
	return s.fakeSignIn.Token(ctx, account)
}

func TestReviewSlowSeal(t *testing.T) {
	c := new(reviewCapture)
	srv := httptest.NewServer(c)
	defer srv.Close()
	s, err := OpenStoreForUpload(t.TempDir(), "acc1", "default")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	seedReview(t, s, "p", 1)
	f, err := s.transfer(t.Context(), "p", "1")
	if err != nil || f == nil {
		t.Fatal(err)
	}
	now := reviewNow
	calls := 0
	sign := &countingSignIn{fakeSignIn: &fakeSignIn{account: "acc1", tokens: []string{"synthetic"}}}
	tr := &Transport{HTTP: srv.Client(), SignIn: sign, Now: func() time.Time { return now }}
	chunk := Chunk{Path: otlpLogsPath, Body: []byte("data"), Records: 1}
	r := &reviewSend{family: f, last: true, key: "1", chunk: chunk, member: &reviewMember{seal: func(context.Context) (bool, error) {
		calls++
		if calls > 1 {
			return false, errInventory
		}
		now = now.Add(3 * time.Minute)
		return true, nil
	}}}
	err = tr.NewRoutePacer().Send(t.Context(), SendRequest{Endpoint: srv.URL, ProjectID: "p", Account: "acc1", Path: chunk.Path, Body: chunk.Body, review: r})
	if err != nil || sign.calls.Load() != 2 || calls != 1 || len(c.markers) != 1 || c.markers[0] == "" {
		t.Fatal(err, sign.calls.Load(), calls, c.markers)
	}
}
