package history

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/builtin"
	"github.com/miradorlabs/terma-cli/internal/relay"
	"github.com/miradorlabs/terma-cli/internal/relay/shape"
	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

type piRig struct {
	t        *testing.T
	home     string
	sessions string
	repoA    string
	repoB    string
	now      time.Time
	sources  []agents.HistorySource
	filter   *relay.ContentFilter

	mu      sync.Mutex
	reject  int
	reqs    map[string][][]byte
	srv     *httptest.Server
	spans   []*tracepb.Span
	records []*logspb.LogRecord
}

func newPiRig(t *testing.T) *piRig {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("Pi is not set up on Windows")
	}
	r := &piRig{t: t, home: t.TempDir(), now: time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC), reqs: map[string][][]byte{}}
	t.Setenv("HOME", r.home)
	t.Setenv("USERPROFILE", r.home)
	for _, k := range []string{"PI_CODING_AGENT_DIR", "PI_CODING_AGENT_SESSION_DIR", "PI_CONFIG_DIR", "XDG_DATA_HOME"} {
		t.Setenv(k, "")
	}
	r.sessions = filepath.Join(r.home, ".pi", "agent", "sessions")
	r.repoA = initTestGitRepo(t, "https://github.com/org-a/repo-a.git")
	r.repoB = initTestGitRepo(t, "https://github.com/org-b/repo-b.git")
	reg := builtin.Agents("")
	for _, s := range reg.With[agents.HistorySource]() {
		if s.SourceSystem() == "pi" || s.SourceSystem() == "omp" {
			r.sources = append(r.sources, s)
		}
	}
	if len(r.sources) != 2 {
		t.Fatalf("history sources = %d, want pi and omp", len(r.sources))
	}
	r.filter = relay.NewContentFilter(reg.With[shape.Capturer]())
	r.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		b, _ := io.ReadAll(req.Body)
		r.mu.Lock()
		defer r.mu.Unlock()
		r.reqs[req.URL.Path] = append(r.reqs[req.URL.Path], b)
		if r.reject > 0 && req.URL.Path == otlpTracesPath {
			r.reject--
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(encodePartialSuccess(1, "bad span"))
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(r.srv.Close)
	return r
}

func (r *piRig) session(dir, id, cwd string, lines ...string) string {
	r.t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		r.t.Fatal(err)
	}
	path := filepath.Join(dir, "2026-11-27T10-00-00-000Z_"+id+".jsonl")
	all := append([]string{`{"type":"session","version":3,"id":"` + id + `","timestamp":"2026-11-27T10:00:00.000Z","cwd":` + mustJSONTest(cwd) + `}`,
		`{"type":"model_change","id":"m-` + id + `","parentId":null,"timestamp":"2026-11-27T10:00:00.100Z","provider":"fake","modelId":"m"}`}, lines...)
	if err := os.WriteFile(path, []byte(strings.Join(all, "\n")+"\n"), 0o600); err != nil {
		r.t.Fatal(err)
	}
	old := r.now.Add(-24 * time.Hour)
	_ = os.Chtimes(path, old, old)
	return path
}

func (r *piRig) editing(id string, paths ...string) []string {
	lines := []string{`{"type":"message","id":"u1","parentId":"m-` + id + `","timestamp":"2026-11-27T10:00:01.000Z","message":{"role":"user","content":"SECRET-PROMPT"}}`}
	var calls []string
	for i, p := range paths {
		calls = append(calls, `{"type":"toolCall","id":"c`+string(rune('0'+i))+`","name":"write","arguments":{"path":`+mustJSONTest(p)+`,"content":"SECRET-CONTENT"}}`)
	}
	lines = append(lines, `{"type":"message","id":"a1","parentId":"u1","timestamp":"2026-11-27T10:00:02.000Z","message":{"role":"assistant","content":[{"type":"text","text":"SECRET-REPLY"},`+strings.Join(calls, ",")+`],"provider":"fake","model":"m","usage":{"input":10,"output":2,"cacheRead":4,"cost":{"total":0.01,"totalFromProvider":false}},"stopReason":"toolUse","timestamp":1795773602000,"durationMs":5}}`)
	parent := "a1"
	for i := range paths {
		id := "t" + string(rune('0'+i))
		lines = append(lines, `{"type":"message","id":"`+id+`","parentId":"`+parent+`","timestamp":"2026-11-27T10:00:03.000Z","message":{"role":"toolResult","toolCallId":"c`+string(rune('0'+i))+`","toolName":"write","content":"SECRET-RESULT","isError":false,"durationMs":1,"timestamp":1795773603000}}`)
		parent = id
	}
	return lines
}

func (r *piRig) run(st routing.State, stateDir string, held map[string]HeldSet, mutate func(*Options)) Summary {
	r.t.Helper()
	r.mu.Lock()
	r.reqs = map[string][][]byte{}
	r.mu.Unlock()
	opts := Options{
		ConsentFor: selectedAgents("pi", "omp"),
		StateDir:   stateDir,
		Profile:    "default",
		Account:    "acc1",
		AuthURL:    "https://auth.example.com",
		Version:    "0.4.0-test",
		State:      st,
		Sources:    r.sources,
		Filter:     r.filter,
		Holdings:   stubHoldings{heldByProject: held},
		Transport: &Transport{
			Version:     "0.4.0-test",
			HTTP:        r.srv.Client(),
			SignIn:      &fakeSignIn{account: "acc1", tokens: []string{"tok1"}},
			BytesPerSec: 1 << 30,
		},
		EndpointFor: func(string) string { return r.srv.URL },
		Now:         func() time.Time { return r.now },
	}
	if mutate != nil {
		mutate(&opts)
	}
	sum, err := Upload(context.Background(), opts)
	if err != nil {
		r.t.Fatal(err)
	}
	r.spans, r.records = nil, nil
	for _, b := range r.reqs[otlpTracesPath] {
		var td tracepb.TracesData
		if err := proto.Unmarshal(b, &td); err != nil {
			r.t.Fatal(err)
		}
		for _, rs := range td.ResourceSpans {
			for _, ss := range rs.ScopeSpans {
				r.spans = append(r.spans, ss.Spans...)
			}
		}
	}
	for _, b := range r.reqs[otlpLogsPath] {
		var ld logspb.LogsData
		if err := proto.Unmarshal(b, &ld); err != nil {
			r.t.Fatal(err)
		}
		for _, rl := range ld.ResourceLogs {
			for _, sl := range rl.ScopeLogs {
				r.records = append(r.records, sl.LogRecords...)
			}
		}
	}
	return sum
}

func (r *piRig) sent() string {
	var b strings.Builder
	for _, bodies := range r.reqs {
		for _, body := range bodies {
			b.Write(body)
		}
	}
	return b.String()
}

func (r *piRig) sessionsSent() []string {
	var out []string
	for _, s := range r.spans {
		if id := spanAttrString(s, semconv.SessionIDKey); !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out
}

func TestPiHistoryUploadPoliciesHoldingsAndSkips(t *testing.T) {
	r := newPiRig(t)
	proj := filepath.Join(r.sessions, "--repo-a--")
	r.session(proj, "pi-clean", r.repoA, r.editing("pi-clean", filepath.Join(r.repoA, "app.go"), filepath.Join(r.repoB, "secret.go"))...)
	r.session(proj, "pi-held", r.repoA, r.editing("pi-held", "held.go")...)
	r.session(proj, "pi-nocwd", "", r.editing("pi-nocwd", "x.go")...)
	r.session(proj, "pi-gone", filepath.Join(r.home, "deleted"), r.editing("pi-gone", "x.go")...)
	forkLines := append([]string{}, r.editing("pi-fork", "f.go")...)
	fork := r.session(proj, "pi-fork", r.repoA, forkLines...)
	data, _ := os.ReadFile(fork)
	_ = os.WriteFile(fork, []byte(strings.Replace(string(data), `"cwd":`, `"parentSession":"/gone/source.jsonl","cwd":`, 1)), 0o600)
	_ = os.Chtimes(fork, r.now.Add(-24*time.Hour), r.now.Add(-24*time.Hour))

	for _, tc := range []struct{ prompts, tools bool }{{true, true}, {true, false}, {false, true}, {false, false}} {
		st := singleProjectRoutingState(r.now, "acc1", "org-a", "project-a", "github.com/org-a/repo-a", tc.prompts, tc.tools)
		held := NewHeldSet()
		held.Add("pi", "pi-held")
		sum := r.run(st, t.TempDir(), map[string]HeldSet{"project-a": held}, nil)
		if sum.SentSessions != 1 || sum.SkippedSessions[SkipAlreadyHeld] != 1 || sum.SkippedSessions[SkipUnreadable] != 1 ||
			sum.SkippedSegments[SkipNoCwd] != 1 || sum.SkippedSegments[SkipMissingCwd] != 1 {
			t.Errorf("prompts=%v tools=%v: sent %d, sessions %v, segments %v", tc.prompts, tc.tools, sum.SentSessions, sum.SkippedSessions, sum.SkippedSegments)
		}
		if got := r.sessionsSent(); !slices.Equal(got, []string{"pi-clean"}) {
			t.Errorf("sessions sent = %v", got)
		}
		sent := r.sent()
		for k, on := range map[string]bool{"SECRET-PROMPT": tc.prompts, "SECRET-REPLY": tc.prompts, "SECRET-RESULT": tc.tools, "SECRET-CONTENT": tc.tools} {
			if strings.Contains(sent, k) != on {
				t.Errorf("prompts=%v tools=%v: %s sent = %v", tc.prompts, tc.tools, k, !on)
			}
		}
		if strings.Contains(sent, "secret.go") && !tc.tools {
			t.Errorf("prompts=%v tools=%v: a cross-repository path left", tc.prompts, tc.tools)
		}
		var touched [][]string
		for _, lr := range r.records {
			if lr.EventName == semconv.TermaFilesTouchedEvent {
				var paths []string
				for _, kv := range lr.Attributes {
					if kv.Key == semconv.TermaFilesPathsKey {
						for _, v := range kv.Value.GetArrayValue().GetValues() {
							paths = append(paths, v.GetStringValue())
						}
					}
				}
				touched = append(touched, paths)
			}
		}
		if len(touched) != 1 || !slices.Equal(touched[0], []string{"app.go"}) {
			t.Errorf("prompts=%v tools=%v: file touches = %v, want app.go alone", tc.prompts, tc.tools, touched)
		}
		for _, s := range r.spans {
			if !hasHistoricalBool(s.Attributes) {
				t.Errorf("span without terma.session.historical")
			}
		}
	}

	st := singleProjectRoutingState(r.now, "acc1", "org-a", "project-a", "github.com/org-a/repo-a", true, true)
	stateDir := t.TempDir()
	r.run(st, stateDir, nil, nil)
	if sum := r.run(st, stateDir, nil, nil); sum.SkippedSessions[SkipAlreadyDone] != 2 || len(r.spans) != 0 {
		t.Errorf("second run: %v, %d spans", sum.SkippedSessions, len(r.spans))
	}
}

func TestPiHistoryUploadWindowsAndRetries(t *testing.T) {
	r := newPiRig(t)
	proj := filepath.Join(r.sessions, "--repo-a--")
	r.session(proj, "pi-old", r.repoA, r.editing("pi-old", "a.go")...)
	recent := r.session(proj, "pi-recent", r.repoA, r.editing("pi-recent", "b.go")...)
	_ = os.Chtimes(recent, r.now.Add(-2*time.Hour), r.now.Add(-2*time.Hour))
	st := singleProjectRoutingState(r.now, "acc1", "org-a", "project-a", "github.com/org-a/repo-a", true, true)

	window := 3 * time.Hour
	sum := r.run(st, t.TempDir(), nil, func(o *Options) { o.ActiveWindow = &window })
	if sum.SkippedSessions[SkipActive] != 1 || !slices.Equal(r.sessionsSent(), []string{"pi-old"}) {
		t.Errorf("active window: %v, sent %v", sum.SkippedSessions, r.sessionsSent())
	}
	sum = r.run(st, t.TempDir(), nil, func(o *Options) { o.Since = r.now.Add(-3 * time.Hour) })
	if sum.SkippedSessions[SkipOutsideSince] != 1 || !slices.Equal(r.sessionsSent(), []string{"pi-recent"}) {
		t.Errorf("since: %v, sent %v", sum.SkippedSessions, r.sessionsSent())
	}

	stateDir := t.TempDir()
	r.reject = 1
	sum = r.run(st, stateDir, nil, nil)
	if sum.SentSessions != 1 || len(sum.Failed) != 1 {
		t.Errorf("a partial success: sent %d failed %v", sum.SentSessions, sum.Failed)
	}
	if sum = r.run(st, stateDir, nil, nil); sum.SkippedSessions[SkipFailedPreviously] != 1 {
		t.Errorf("a rejected session waits for --retry-failed: %v", sum.SkippedSessions)
	}
	if sum = r.run(st, stateDir, nil, func(o *Options) { o.RetryFailed = true }); sum.SentSessions != 1 {
		t.Errorf("--retry-failed: sent %d, %v", sum.SentSessions, sum.SkippedSessions)
	}
}

func TestPiAndOMPShareAnAgentDirWithoutDuplicates(t *testing.T) {
	r := newPiRig(t)
	shared := filepath.Join(r.home, "shared-agent")
	t.Setenv("PI_CODING_AGENT_DIR", shared)
	proj := filepath.Join(shared, "sessions", "--repo-a--")
	r.session(proj, "pi-own", r.repoA, r.editing("pi-own", "a.go")...)
	neither := filepath.Join(proj, "2026-11-27T10-00-00-000Z_neither.jsonl")
	_ = os.WriteFile(neither, []byte(`{"type":"session","version":3,"id":"neither","timestamp":"2026-11-27T10:00:00Z","cwd":`+mustJSONTest(r.repoA)+`}`+"\n"+
		`{"type":"message","id":"u1","parentId":null,"timestamp":"2026-11-27T10:00:01.000Z","message":{"role":"user","content":"x"}}`+"\n"), 0o600)
	_ = os.Chtimes(neither, r.now.Add(-24*time.Hour), r.now.Add(-24*time.Hour))
	omp := filepath.Join(proj, "2026-11-27T10-00-00-000Z_omp-own.jsonl")
	_ = os.WriteFile(omp, []byte(strings.Join([]string{
		`{"type":"session","version":3,"id":"omp-own","timestamp":"2026-11-27T10:00:00Z","cwd":` + mustJSONTest(r.repoA) + `}`,
		`{"type":"model_change","id":"m1","parentId":null,"model":"fake/m"}`,
		`{"type":"message","id":"a1","timestamp":"2026-11-27T10:00:02Z","message":{"role":"assistant","model":"m","stopReason":"stop","duration":100,"timestamp":1795773602000,"usage":{"input":1,"output":1},"content":[{"type":"text","text":"ok"}]}}`,
	}, "\n")+"\n"), 0o600)
	_ = os.Chtimes(omp, r.now.Add(-24*time.Hour), r.now.Add(-24*time.Hour))
	unsharedOMP := filepath.Join(r.home, ".omp", "agent", "sessions", "--repo-a--")
	r.session(unsharedOMP, "stale-pi", r.repoA, r.editing("stale-pi", "s.go")...)

	st := singleProjectRoutingState(r.now, "acc1", "org-a", "project-a", "github.com/org-a/repo-a", true, true)
	sum := r.run(st, t.TempDir(), nil, nil)
	if sum.SentSessions != 2 {
		t.Errorf("sent %d sessions, want pi-own and omp-own", sum.SentSessions)
	}
	var pi, other int
	for _, s := range r.spans {
		switch {
		case spanAttrString(s, semconv.SessionIDKey) == "pi-own":
			pi++
		case slices.ContainsFunc([]string{"pi-own", "neither", "stale-pi"}, func(id string) bool { return strings.Contains(string(mustMarshal(t, s)), id) }):
			t.Errorf("a Pi transcript went out as OMP's or twice: %v", s.Name)
		default:
			other++
		}
	}
	if pi == 0 || other == 0 {
		t.Errorf("pi spans %d, omp spans %d", pi, other)
	}
}

func mustMarshal(t *testing.T, m proto.Message) []byte {
	t.Helper()
	b, err := proto.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
