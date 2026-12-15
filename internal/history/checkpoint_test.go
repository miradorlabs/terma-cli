package history

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
)

func TestChainHashCoversPathAndBodyBoundaries(t *testing.T) {
	t.Parallel()
	var zero [32]byte
	a := nextChainHash(zero, "/v1/logs", []byte("ab"))
	if a != nextChainHash(zero, "/v1/logs", []byte("ab")) {
		t.Fatal("chain hash is not deterministic")
	}
	if a == nextChainHash(zero, "/v1/logsa", []byte("b")) {
		t.Fatal("chain hash ignores the path/body boundary")
	}
	if a == nextChainHash(nextChainHash(zero, "x", nil), "/v1/logs", []byte("ab")) {
		t.Fatal("chain hash ignores the previous link")
	}
}

func TestCheckpointerSkipsAckedChunksAndDetectsDrift(t *testing.T) {
	t.Parallel()
	chunks := []Chunk{{Path: "/a", Body: []byte("one")}, {Path: "/a", Body: []byte("two")}, {Path: "/b", Body: []byte("three")}}
	first := newChunkCheckpointer(checkpointState{})
	var hash string
	for i, ch := range chunks[:2] {
		if skip, err := first.observe(ch); skip || err != nil {
			t.Fatalf("chunk %d: skip=%v err=%v on a fresh session", i, skip, err)
		}
		_, hash = first.acked()
	}
	resumed := newChunkCheckpointer(checkpointState{acked: 2, hash: hash})
	for i, ch := range chunks {
		skip, err := resumed.observe(ch)
		if err != nil || skip != (i < 2) {
			t.Fatalf("chunk %d: skip=%v err=%v, want skip only the two acked chunks", i, skip, err)
		}
	}
	if err := resumed.verifyEOF(); err != nil {
		t.Fatal(err)
	}
	drift := newChunkCheckpointer(checkpointState{acked: 2, hash: hash})
	if _, err := drift.observe(Chunk{Path: "/a", Body: []byte("ONE")}); err != nil {
		t.Fatalf("first replayed chunk err=%v, want the check deferred to the last acked chunk", err)
	}
	if _, err := drift.observe(chunks[1]); !errors.Is(err, errCheckpointMismatch) {
		t.Fatalf("drifted replay err=%v, want errCheckpointMismatch", err)
	}
	short := newChunkCheckpointer(checkpointState{acked: 2, hash: hash})
	if _, err := short.observe(chunks[0]); err != nil {
		t.Fatal(err)
	}
	if err := short.verifyEOF(); !errors.Is(err, errCheckpointMismatch) {
		t.Fatalf("shorter replay err=%v, want errCheckpointMismatch", err)
	}
	if got := hex.EncodeToString(make([]byte, 32)); len(got) != len(hash) {
		t.Fatalf("hash %q is not hex sha-256", hash)
	}
}

type chunkRig struct {
	srv      *httptest.Server
	mu       sync.Mutex
	posted   []string
	okBudget atomic.Int64
}

func newChunkRig(t *testing.T) *chunkRig {
	t.Helper()
	r := &chunkRig{}
	r.okBudget.Store(1 << 30)
	r.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		raw, _ := io.ReadAll(req.Body)
		if r.okBudget.Add(-1) < 0 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		r.mu.Lock()
		r.posted = append(r.posted, string(raw))
		r.mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(r.srv.Close)
	return r
}

func (r *chunkRig) chunksPosted() []int {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []int
	for _, body := range r.posted {
		for i := range 20 {
			if strings.Contains(body, fmt.Sprintf("CHUNK_%02d_", i)) {
				out = append(out, i)
			}
		}
	}
	r.posted = nil
	return out
}

func chunkedSession(n int, now time.Time, tag string) *stubHistorySource {
	src := &stubHistorySource{source: "claude", segments: map[string][]agents.HistorySegment{}}
	at := now.Add(-48 * time.Hour)
	src.files = []agents.HistoryFile{{SourceSystem: "claude", SessionID: "s-01", ModTime: at}}
	for i := range n {
		text := fmt.Sprintf("CHUNK_%02d_%s_%s", i, tag, strings.Repeat("x", 3000))
		src.segments["s-01"] = append(src.segments["s-01"], makeNativeSegment("claude", "s-01", "", text, at.Add(time.Duration(i)*time.Second)))
	}
	return src
}

func chunkOpts(t *testing.T, r *chunkRig, src *stubHistorySource) (Options, string) {
	t.Helper()
	opts, stateDir := queueTestOpts(t, r.srv, 1, src)
	opts.MaxReqBytes = 4096
	opts.Transport.InitialBackoff = time.Millisecond
	opts.Transport.MaxBackoff = time.Millisecond
	opts.Transport.Sleep = func(ctx context.Context, _ time.Duration) error { return ctx.Err() }
	return opts, stateDir
}

func runChunked(t *testing.T, opts Options) (Summary, int) {
	t.Helper()
	starts := 0
	opts.Progress = func(ev ProgressEvent) {
		if ev.Kind == ProgressSessionStart {
			starts++
		}
	}
	sum, err := Upload(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	return sum, starts
}

func TestGiantSessionResumesAtTheNextChunkAcrossVersions(t *testing.T) {
	t.Parallel()
	r := newChunkRig(t)
	src := chunkedSession(6, poisonNow, "a")
	opts, stateDir := chunkOpts(t, r, src)
	opts.Version = "ver-one"
	r.okBudget.Store(3)
	runChunked(t, opts)
	if got := r.chunksPosted(); fmt.Sprint(got) != "[0 1 2]" {
		t.Fatalf("first run posted %v, want chunks 0-2 before the outage", got)
	}
	rec, ok := loadQueueState(t, stateDir).InProgress[SessionKey("claude", "s-01")]
	if !ok || rec.AckedChunks != 3 || rec.AckedChainHash == "" || rec.StampVersion != "ver-one" || rec.ChunkTargetBytes != TargetChunkBytes {
		t.Fatalf("checkpoint = %+v (present %v), want 3 acked chunks stamped ver-one", rec, ok)
	}
	r.okBudget.Store(1 << 30)
	opts.Version = "ver-two"
	sum, starts := runChunked(t, opts)
	if got := r.chunksPosted(); fmt.Sprint(got) != "[3 4 5]" {
		t.Fatalf("resumed run posted %v, want only chunks 3-5", got)
	}
	if sum.SentSessions != 1 || sum.SentRecords != 6 || starts != 1 {
		t.Fatalf("sent=%d records=%d starts=%d, want the whole session counted once", sum.SentSessions, sum.SentRecords, starts)
	}
	st := loadQueueState(t, stateDir)
	if !st.IsDone(SessionKey("claude", "s-01")) || st.IsInProgress(SessionKey("claude", "s-01")) {
		t.Fatalf("state = %+v, want the session done", st)
	}
}

func TestCheckpointDriftRestartsFromTheFirstChunk(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		next *stubHistorySource
		want string
	}{
		{"earlier chunk changed", chunkedSession(6, poisonNow, "b"), "[0 1 2 3 4 5]"},
		{"shorter replay", chunkedSession(2, poisonNow, "a"), "[0 1]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newChunkRig(t)
			src := chunkedSession(6, poisonNow, "a")
			opts, stateDir := chunkOpts(t, r, src)
			r.okBudget.Store(3)
			runChunked(t, opts)
			r.chunksPosted()
			r.okBudget.Store(1 << 30)
			cwd := src.segments["s-01"][0].Cwd
			src.segments = tc.next.segments
			for i := range src.segments["s-01"] {
				src.segments["s-01"][i].Cwd = cwd
			}
			sum, starts := runChunked(t, opts)
			if got := r.chunksPosted(); fmt.Sprint(got) != tc.want {
				t.Fatalf("posted %v, want %s after the checkpoint stopped matching", got, tc.want)
			}
			if sum.SentSessions != 1 || starts != 1 {
				t.Fatalf("sent=%d starts=%d, want one session and no duplicate session_start", sum.SentSessions, starts)
			}
			if st := loadQueueState(t, stateDir); !st.IsDone(SessionKey("claude", "s-01")) {
				t.Fatalf("state = %+v, want done", st)
			}
		})
	}
}

func TestBackgroundStrikeCooldownSparesHealthySessionsInShortOutages(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		supervised bool
		lastStrike time.Duration
		want       int
	}{
		{"background inside the cooldown", true, time.Hour, 1},
		{"background after the cooldown", true, 7 * time.Hour, 2},
		{"foreground ignores the cooldown", false, time.Hour, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newPoisonRig(t, 1, 1, statusFor(http.StatusInternalServerError))
			r.opts.Supervised = tc.supervised
			r.seed(func(st *RouteState) {
				seedStruck(st, "s-01", 1, poisonNow.Add(-47*time.Hour))
				rec := st.InProgress[SessionKey("claude", "s-01")]
				rec.LastStrikeAt = poisonNow.Add(-tc.lastStrike)
				st.InProgress[SessionKey("claude", "s-01")] = rec
			})
			for range 3 {
				r.run()
			}
			st := r.state()
			if tc.supervised {
				if got, ok := attemptsOf(st, "s-01"); !ok || got != tc.want {
					t.Fatalf("attempts = %d (in progress %v), want %d", got, ok, tc.want)
				}
				return
			}
			if _, failed := st.IsFailed(SessionKey("claude", "s-01")); !failed {
				t.Fatalf("foreground runs should quarantine after %d strikes, state %+v", maxInProgressFailures, st)
			}
		})
	}
}
