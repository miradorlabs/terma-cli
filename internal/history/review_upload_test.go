package history

import (
	"context"
	"encoding/binary"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/sendas"
)

var reviewNow = time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)

type reviewCapture struct {
	endResponse                      func(http.ResponseWriter, *http.Request, int)
	mu                               sync.Mutex
	markers, paths, bodies, projects []string
	ends                             [][]byte
	respond                          func(http.ResponseWriter, int)
}

func (c *reviewCapture) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	c.mu.Lock()
	defer c.mu.Unlock()
	w.Header().Set(reviewHeader, "1")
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

func reviewOptions(t *testing.T, c *reviewCapture, src *stubHistorySource) Options {
	t.Helper()
	srv := httptest.NewServer(c)
	t.Cleanup(srv.Close)
	o, _ := queueTestOpts(t, srv, 1, src)
	o.State.Profile = o.Profile
	o.ReviewUploads = true
	o.UserIDFor = func(routing.Project, string) string { return "person" }
	return o
}

func requireClose(t *testing.T, o Options, c *reviewCapture, want ...uint32) {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	var b []byte
	if len(c.ends) > 0 {
		b = c.ends[len(c.ends)-1]
	} else {
		s, err := OpenStoreForUpload(o.StateDir, o.Account, o.Profile)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = s.Close() }()
		if err := s.db.QueryRowContext(t.Context(), "SELECT notice FROM review_runs ORDER BY rowid DESC LIMIT 1").Scan(&b); err != nil {
			t.Fatal(err)
		}
	}
	if len(b) != 77 {
		t.Fatalf("missing end %x", b)
	}
	for i, v := range want {
		if got := binary.BigEndian.Uint32(b[17+i*4:]); got != v {
			t.Fatalf("position %d got %d want %d end %x", i, got, v, b)
		}
	}
}

func TestReviewFamilyOrder(t *testing.T) {
	for _, mode := range []string{"interactive", "desktop", "supervised"} {
		t.Run(mode, func(t *testing.T) {
			src := numberedSessions("", 4, reviewNow)
			src.files[0].ParentSessionID = "s-04"
			src.files[2].ModTime = reviewNow.Add(-2 * time.Hour)
			c := new(reviewCapture)
			o := reviewOptions(t, c, src)
			o.PlanFirst = mode == "desktop"
			o.Supervised = mode == "supervised"
			sum, err := Upload(t.Context(), o)
			if err != nil || sum.SentSessions != 4 {
				t.Fatal(err, sum)
			}
			c.mu.Lock()
			for i, part := range []string{"/1/3/1/0/0/", "/1/3/1/1/1/", "/2/3/1/0/1/", "/3/3/1/0/1/"} {
				if !strings.Contains(c.markers[i], part) || !strings.Contains(c.bodies[i], []string{"s-04", "s-01", "s-02", "s-03"}[i]) {
					t.Errorf("wrong sequence %d %v", i, c.markers)
				}
			}
			c.mu.Unlock()
			requireClose(t, o, c, 3, 3, 0, 0, 0, 0, 0)
		})
	}
}

func TestReviewLegacyRetiresBeforeFallback(t *testing.T) {
	src := numberedSessions("", 2, reviewNow)
	src.files[1].ParentSessionID = "s-01"
	c := &reviewCapture{respond: func(w http.ResponseWriter, n int) {
		if n == 1 {
			w.WriteHeader(404)
		}
	}}
	o := reviewOptions(t, c, src)
	sum, err := Upload(t.Context(), o)
	if err != nil || sum.SentSessions != 2 {
		t.Fatal(err, sum)
	}
	if len(c.markers) != 3 || c.markers[0] == "" || c.markers[1] != "" || c.markers[2] != "" {
		t.Fatal(c.markers)
	}
	requireClose(t, o, c, 1, 0, 0, 0, 1, 0, 0)
}

func TestReviewResumeAfterInterruptedParent(t *testing.T) {
	src := numberedSessions("", 2, reviewNow)
	src.files[1].ParentSessionID = "s-01"
	c := new(reviewCapture)
	o := reviewOptions(t, c, src)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	o.Progress = func(ev ProgressEvent) {
		if ev.Kind == ProgressSessionDone {
			cancel()
		}
	}
	if _, err := Upload(ctx, o); err == nil {
		t.Fatal("expected cancellation")
	}
	o.Progress = nil
	o.PlanFirst = true
	sum, err := Upload(t.Context(), o)
	if err != nil || sum.SentSessions != 1 {
		t.Fatal(err, sum)
	}
	if len(c.markers) != 2 || !strings.Contains(c.markers[1], "/1/1/1/1/1/") || strings.Split(c.markers[0], "/")[1] != strings.Split(c.markers[1], "/")[1] {
		t.Fatal(c.markers)
	}
	requireClose(t, o, c, 1, 1, 0, 0, 0, 0, 0)
}

func (*stubHistorySource) HistoryLogWitness(name string) bool {
	return name == "claude_code.user_prompt"
}

func TestReviewConformance(t *testing.T) {
	reg, sources := historySources(t)
	drivers := conformanceDrivers()
	for _, src := range sources {
		t.Run(src.Name(), func(t *testing.T) {
			if !reg.IsSupported(src.Name()) {
				t.Skip("unsupported on this platform")
			}
			drv := drivers[src.Name()]
			e := newConfEnv(t, src, drv)
			drv.session(e, "RW", e.repoA)
			c := new(reviewCapture)
			srv := httptest.NewServer(c)
			t.Cleanup(srv.Close)
			st := singleProjectRoutingState(e.now, "acc1", "org-a", "project-a", "github.com/org-a/app", true, true)
			st.Profile = "default"
			o := uploadOpts(e.stateDir, st, srv, e.now, src)
			o.Filter = confFilter()
			o.ConsentFor = selectedAgents(src.Name())
			o.ReviewUploads = true
			o.UserIDFor = func(routing.Project, string) string { return "person" }
			sum, err := Upload(t.Context(), o)
			if err != nil || sum.SentSessions == 0 || len(c.markers) == 0 || c.markers[len(c.markers)-1] == "" || len(c.ends) != 1 {
				t.Fatalf("err=%v summary=%+v requests=%v ends=%x", err, sum, c.markers, c.ends)
			}
			requireClose(t, o, c, 1, 1)
		})
	}
}

func TestReviewFamilyConformance(t *testing.T) {
	reg, sources := historySources(t)
	for _, src := range sources {
		drv := conformanceDrivers()[src.Name()]
		for _, scenario := range []string{"nested", "prior", "fork", "split"} {
			t.Run(src.Name()+"/"+scenario, func(t *testing.T) {
				if !reg.IsSupported(src.Name()) {
					t.Skip("unsupported platform")
				}
				e := newConfEnv(t, src, drv)
				var prior string
				switch scenario {
				case "nested", "prior":
					if !drv.caps.subagent {
						t.Skip("no nested session format")
					}
					pair := drv.subagent(e, "SA")
					if scenario == "prior" {
						if !drv.caps.parentPresent {
							t.Skip("single file family")
						}
						prior = pair.parentID
					}
				case "fork":
					if !drv.caps.fork {
						t.Skip("no fork format")
					}
					drv.fork(e, "FK")
				case "split":
					if !drv.caps.multiCwd && !drv.caps.companionCwd {
						t.Skip("no multi-project format")
					}
					drv.split(e, "MX")
				}
				state := conformanceRoutingState(e.now)
				state.Profile = "default"
				run := func(enabled bool) *reviewCapture {
					c := new(reviewCapture)
					srv := httptest.NewServer(c)
					defer srv.Close()
					dir := t.TempDir()
					if prior != "" {
						rs := NewRouteState("acc1", "default", "enr-p", "project-p")
						rs.MarkDone(src.SourceSystem(), prior, e.now.Add(-time.Hour), 1, 1)
						if err := SaveState(dir, rs); err != nil {
							t.Fatal(err)
						}
					}
					o := uploadOpts(dir, state, srv, e.now, src)
					o.Filter = confFilter()
					o.ConsentFor = selectedAgents(src.Name())
					o.Transport.Compress = false
					o.ReviewUploads = enabled
					o.UserIDFor = func(routing.Project, string) string { return "person" }
					sum, err := Upload(t.Context(), o)
					if err != nil || len(sum.Failed) > 0 || len(sum.ProjectIssues) > 0 {
						t.Fatal(sum, err)
					}
					return c
				}
				base := run(false)
				head := run(true)
				normalized := func(c *reviewCapture) []string {
					var out []string
					for i, body := range c.bodies {
						out = append(out, reviewHash(c.projects[i], c.paths[i], body))
					}
					slices.Sort(out)
					return out
				}
				if len(base.bodies) == 0 || !slices.Equal(normalized(base), normalized(head)) {
					t.Fatal("ordinary upload diverged", normalized(base), normalized(head))
				}
				if len(head.ends) == 0 || len(base.ends) != 0 {
					t.Fatal("wrong end count", len(head.ends))
				}
				marked, seals := 0, 0
				for _, h := range head.markers {
					if h == "" {
						continue
					}
					marked++
					if strings.Split(h, "/")[6] == "1" {
						seals++
					}
				}
				var sent int
				for _, b := range head.ends {
					sent += int(binary.BigEndian.Uint32(b[21:]))
				}
				t.Logf("requests=%d marked=%d seals=%d sent=%d ends=%d", len(head.bodies), marked, seals, sent, len(head.ends))
				if seals != sent || prior != "" && marked != 0 || scenario == "nested" && sent != 1 {
					t.Fatal("unproven family")
				}
			})
		}
	}
}
