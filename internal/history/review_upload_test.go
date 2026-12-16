//go:build historyupload_qa

package history

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/sendas"
)

type reviewCapture struct {
	before                           func()
	endResponse                      func(http.ResponseWriter, *http.Request, int)
	mu                               sync.Mutex
	markers, paths, bodies, projects []string
	ends                             [][]byte
	respond                          func(http.ResponseWriter, int)
}

func (c *reviewCapture) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	if c.before != nil && r.URL.Path != endPath {
		c.before()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	w.Header().Set(reviewHeader, "2")
	if r.URL.Path == endPath {
		c.ends = append(c.ends, b)
		if c.endResponse != nil {
			c.endResponse(w, r, len(c.ends))
			return
		}
		w.WriteHeader(204)
		return
	}
	c.bodies = append(c.bodies, string(b))
	c.projects = append(c.projects, r.Header.Get(sendas.ProjectHeader))
	c.paths = append(c.paths, r.URL.Path)
	c.markers = append(c.markers, r.Header.Get(reviewHeader))
	w.Header().Set(sessionHeader, "1")
	if c.respond != nil {
		c.respond(w, len(c.markers))
	}
}

func captureOptions(e *confEnv, c *reviewCapture, src ...agents.HistorySource) Options {
	srv := httptest.NewServer(c)
	e.t.Cleanup(srv.Close)
	st := singleProjectRoutingState(e.now, "acc1", "org-a", "project-a", "github.com/org-a/app", true, true)
	st.Profile = "default"
	o := uploadOpts(e.stateDir, st, srv, e.now, src...)
	var names []string
	for _, s := range src {
		names = append(names, s.Name())
	}
	o.Filter = confFilter()
	o.ConsentFor = selectedAgents(names...)
	o.ReviewUploads = true
	o.ReviewAllowed = func() bool { return true }
	o.ReviewGeneration = "fixture"
	o.UserIDFor = func(routing.Project, string) string { return "person" }
	return o
}

func requireEnd(t *testing.T, b []byte, source string, want ...uint32) {
	t.Helper()
	if len(b) != endLength+len(source) || string(b[18:18+len(source)]) != source {
		t.Fatal("invalid finish")
	}
	for i, v := range want {
		if got := binary.BigEndian.Uint32(b[18+len(source)+4*i:]); got != v {
			t.Fatalf("counter %d got %d want %d", i, got, v)
		}
	}
}

func TestUploadV2UntrackedSources(t *testing.T) {
	_, sources := historySources(t)
	for _, src := range sources {
		if proofSource(src) {
			continue
		}
		t.Run(src.SourceSystem(), func(t *testing.T) {
			drv := conformanceDrivers()[src.Name()]
			e := newConfEnv(t, src, drv)
			drv.session(e, "RW", e.repoA)
			c := new(reviewCapture)
			o := captureOptions(e, c, src)
			sum, err := Upload(t.Context(), o)
			if err != nil || sum.SentSessions == 0 || len(c.markers) == 0 || len(c.ends) != 1 {
				t.Fatalf("sent=%d data=%d ends=%d skipped=%v err=%v", sum.SentSessions, len(c.markers), len(c.ends), sum.SkippedSessions, err)
			}
			for _, m := range c.markers {
				if m != "" {
					t.Fatal("unsupported proof")
				}
			}
			requireEnd(t, c.ends[0], src.SourceSystem(), 1, 0, 0, 0, 1, 0, 0)
		})
	}
}

func vectorSource(t *testing.T, name string) agents.HistorySource {
	_, sources := historySources(t)
	for _, s := range sources {
		if s.SourceSystem() == name {
			return s
		}
	}
	t.Fatal("source missing")
	return nil
}

func vectorFixture(t *testing.T, name string) (*confEnv, *reviewCapture, Options) {
	src := vectorSource(t, name)
	e := newConfEnv(t, src, conformanceDrivers()[src.Name()])
	c := new(reviewCapture)
	return e, c, captureOptions(e, c, src)
}

func vectorFile(e *confEnv, source string, lines []json.RawMessage) string {
	v := readVectors(e.t)
	path := filepath.Join(e.home, ".codex/sessions/2026/01/01/rollout-2026-01-01T00-00-00-"+v.Root+".jsonl")
	if source == "claude" {
		path = filepath.Join(e.home, ".claude/projects/-work-shop/019b78a0-0000-7000-8000-000000000049.jsonl")
	}
	var b bytes.Buffer
	for _, item := range lines {
		if err := json.Compact(&b, item); err != nil {
			e.t.Fatal(err)
		}
		b.WriteByte('\n')
	}
	body := strings.ReplaceAll(strings.ReplaceAll(b.String(), "/work/shop", filepath.ToSlash(e.repoA)), "https://github.com/example/shop.git", confRemoteA)
	e.write(path, body)
	return path
}

func TestUploadV2Modes(t *testing.T) {
	v := readVectors(t)
	for _, mode := range []string{"foreground", "desktop", "supervised"} {
		for source, lines := range map[string][]json.RawMessage{"codex": v.Codex, "claude": v.Claude} {
			t.Run(mode+"/"+source, func(t *testing.T) {
				e, c, o := vectorFixture(t, source)
				vectorFile(e, source, lines)
				o.PlanFirst = mode == "desktop"
				o.Supervised = mode == "supervised"
				total := "0"
				if o.PlanFirst {
					total = "1"
				}
				sum, err := Upload(t.Context(), o)
				if err != nil || sum.SentSessions != 1 || len(c.markers) != 1 || len(c.ends) != 1 {
					t.Fatalf("sent=%d data=%d ends=%d skips=%v err=%v", sum.SentSessions, len(c.markers), len(c.ends), sum.SkippedSessions, err)
				}
				if !strings.Contains(c.markers[0], "/"+source+"/1/"+total+"/1/0/1/") {
					t.Fatal("missing final marker")
				}
				requireEnd(t, c.ends[0], source, 1, 1, 0, 0, 0, 0, 0)
				if _, err := Upload(t.Context(), o); err != nil || len(c.ends) != 2 || len(c.markers) != 1 {
					t.Fatal("reimport", err)
				}
				requireEnd(t, c.ends[1], source, 0, 0, 0, 0, 0, 0, 1)
				if bytes.Equal(c.ends[0][1:17], c.ends[1][1:17]) {
					t.Fatal("run reused")
				}
			})
		}
	}
}
