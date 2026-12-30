package history

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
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
	_ "modernc.org/sqlite"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/builtin"
	"github.com/miradorlabs/terma-cli/internal/relay"
	"github.com/miradorlabs/terma-cli/internal/relay/shape"
	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/sendas"
)

const ocDDL = `
CREATE TABLE session (id text PRIMARY KEY, project_id text NOT NULL, parent_id text, slug text NOT NULL, directory text NOT NULL, title text NOT NULL, version text NOT NULL, time_created integer NOT NULL, time_updated integer NOT NULL, time_compacting integer);
CREATE TABLE message (id text PRIMARY KEY, session_id text NOT NULL, time_created integer NOT NULL, time_updated integer NOT NULL, data text NOT NULL);
CREATE TABLE part (id text PRIMARY KEY, message_id text NOT NULL, session_id text NOT NULL, time_created integer NOT NULL, time_updated integer NOT NULL, data text NOT NULL);
CREATE TABLE session_v2 (id text PRIMARY KEY, project_id text NOT NULL, parent_id text, fork_session_id text, fork_boundary text, slug text NOT NULL, directory text NOT NULL, title text, version text NOT NULL, time_created integer NOT NULL, time_updated integer NOT NULL, time_busy integer, time_idle integer, time_compacting integer);
CREATE TABLE session_message (id text PRIMARY KEY, session_id text NOT NULL, type text NOT NULL, seq integer NOT NULL, time_created integer NOT NULL, time_updated integer NOT NULL, data text NOT NULL);
CREATE TABLE session_part (message_id text NOT NULL, session_id text NOT NULL, ordinal integer NOT NULL, type text NOT NULL, call_id text, time_created integer NOT NULL, time_updated integer NOT NULL, data text NOT NULL, PRIMARY KEY (message_id, ordinal));`

type ocRig struct {
	t       *testing.T
	dataDir string
	db      *sql.DB
	at      int64
	src     agents.HistorySource
	filter  *relay.ContentFilter
}

func newOCRig(t *testing.T) *ocRig {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	t.Setenv("OPENCODE_DB", "")
	r := &ocRig{t: t, dataDir: filepath.Join(home, ".local", "share", "opencode"), at: time.Now().Add(-48 * time.Hour).UnixMilli()}
	r.db = r.open("opencode.db", ocDDL)
	reg := builtin.Agents("")
	for _, s := range reg.With[agents.HistorySource]() {
		if s.SourceSystem() == "opencode" {
			r.src = s
		}
	}
	if r.src == nil {
		t.Fatal("no opencode history source")
	}
	if _, ok := r.src.(agents.HistorySessionStatter); !ok {
		t.Fatal("the opencode source must stat sessions itself")
	}
	r.filter = relay.NewContentFilter(reg.With[shape.Capturer]())
	return r
}

func (r *ocRig) open(name, ddl string) *sql.DB {
	r.t.Helper()
	if err := os.MkdirAll(r.dataDir, 0o755); err != nil {
		r.t.Fatal(err)
	}
	db, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: "/" + strings.TrimPrefix(filepath.ToSlash(filepath.Join(r.dataDir, name)), "/")}).String())
	if err != nil {
		r.t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	r.t.Cleanup(func() { _ = db.Close() })
	if ddl != "" {
		if _, err := db.Exec(ddl); err != nil {
			r.t.Fatal(err)
		}
	}
	return db
}

func (r *ocRig) exec(q string, args ...any) {
	r.t.Helper()
	if _, err := r.db.Exec(q, args...); err != nil {
		r.t.Fatalf("%s: %v", q, err)
	}
}

func ocJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

type ocObj = map[string]any

func (r *ocRig) v1(id, parent, dir, title string) {
	var p any
	if parent != "" {
		p = parent
	}
	r.exec(`INSERT INTO session VALUES (?, 'p', ?, 's', ?, ?, '1.19.6', ?, ?, NULL)`, id, p, dir, title, r.at, r.at+1)
}

func (r *ocRig) turn(sid, n, cwd, prompt string, extraParts ...ocObj) {
	at := r.at + int64(len(n))*100 + int64(n[len(n)-1])
	r.exec(`INSERT INTO message VALUES (?, ?, ?, ?, ?)`, sid+"-u"+n, sid, at, at, ocJSON(ocObj{"role": "user", "time": ocObj{"created": at}}))
	r.exec(`INSERT INTO part VALUES (?, ?, ?, ?, ?, ?)`, sid+"-pu"+n, sid+"-u"+n, sid, at, at, ocJSON(ocObj{"type": "text", "text": prompt}))
	r.exec(`INSERT INTO message VALUES (?, ?, ?, ?, ?)`, sid+"-a"+n, sid, at+1, at+5, ocJSON(ocObj{
		"role": "assistant", "parentID": sid + "-u" + n, "modelID": "m", "providerID": "fake", "path": ocObj{"cwd": cwd},
		"tokens": ocObj{"input": 3, "output": 1}, "cost": 0.01, "time": ocObj{"created": at + 1, "completed": at + 5},
	}))
	r.exec(`INSERT INTO part VALUES (?, ?, ?, ?, ?, ?)`, sid+"-pa"+n, sid+"-a"+n, sid, at+2, at+2, ocJSON(ocObj{"type": "text", "text": "REPLY-" + prompt}))
	for i, p := range extraParts {
		r.exec(`INSERT INTO part VALUES (?, ?, ?, ?, ?, ?)`, fmt.Sprintf("%s-px%s%d", sid, n, i), sid+"-a"+n, sid, at+3, at+3, ocJSON(p))
	}
}

type ocCapture struct {
	mu        sync.Mutex
	byProject map[string][]string
	spans     map[string][]*tracepb.Span
	logs      map[string][]*logspb.LogRecord
	srv       *httptest.Server
}

func newOCCapture(t *testing.T) *ocCapture {
	c := &ocCapture{byProject: map[string][]string{}, spans: map[string][]*tracepb.Span{}, logs: map[string][]*logspb.LogRecord{}}
	c.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		b, _ := io.ReadAll(req.Body)
		project := req.Header.Get(sendas.ProjectHeader)
		c.mu.Lock()
		defer c.mu.Unlock()
		c.byProject[project] = append(c.byProject[project], string(b))
		if req.URL.Path == otlpTracesPath {
			var td tracepb.TracesData
			_ = proto.Unmarshal(b, &td)
			for _, rs := range td.ResourceSpans {
				for _, ss := range rs.ScopeSpans {
					c.spans[project] = append(c.spans[project], ss.Spans...)
				}
			}
		} else {
			var ld logspb.LogsData
			_ = proto.Unmarshal(b, &ld)
			for _, rl := range ld.ResourceLogs {
				for _, sl := range rl.ScopeLogs {
					c.logs[project] = append(c.logs[project], sl.LogRecords...)
				}
			}
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(c.srv.Close)
	return c
}

func (c *ocCapture) sent(project string) string { return strings.Join(c.byProject[project], "\n") }

func (r *ocRig) upload(st routing.State, c *ocCapture, mutate func(*Options)) (Summary, error) {
	r.t.Helper()
	opts := uploadOpts(r.t.TempDir(), st, c.srv, time.Now(), r.src)
	opts.Filter = r.filter
	opts.ConsentFor = selectedAgents("opencode")
	if mutate != nil {
		mutate(&opts)
	}
	return Upload(context.Background(), opts)
}

func touchedPaths(logs []*logspb.LogRecord) [][]string {
	var out [][]string
	for _, l := range logs {
		if l.EventName != semconv.TermaFilesTouchedEvent {
			continue
		}
		var paths []string
		for _, kv := range l.Attributes {
			if kv.Key == semconv.TermaFilesPathsKey {
				for _, v := range kv.Value.GetArrayValue().GetValues() {
					paths = append(paths, v.GetStringValue())
				}
			}
		}
		out = append(out, paths)
	}
	return out
}

func spanKeys(spans []*tracepb.Span) []string {
	var keys []string
	for _, s := range spans {
		for _, kv := range s.Attributes {
			if !slices.Contains(keys, kv.Key) {
				keys = append(keys, kv.Key)
			}
		}
	}
	slices.Sort(keys)
	return keys
}

func TestOpenCodeHistoryFollowsTheProjectsContentPolicy(t *testing.T) {
	r := newOCRig(t)
	repoA := initTestGitRepo(t, "https://github.com/org-a/app.git")
	repoB := initTestGitRepo(t, "https://github.com/org-b/secret.git")
	if err := os.Symlink(t.TempDir(), filepath.Join(repoA, "sublink")); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symlinks need Developer Mode or an elevated account on Windows: %v", err)
		}
		t.Fatal(err)
	}
	r.v1("ses_pol", "", repoA, "SECRET-TITLE")
	r.turn("ses_pol", "1", repoA, "SECRET-PROMPT",
		ocObj{"type": "tool", "callID": "c1", "tool": "write", "state": ocObj{"status": "completed", "title": "SECRET-TOOLTITLE", "input": ocObj{"filePath": "app.go", "content": "SECRET-CONTENT"}, "output": "SECRET-RESULT"}},
		ocObj{"type": "tool", "callID": "c2", "tool": "apply_patch", "state": ocObj{"status": "completed", "input": ocObj{}, "output": "ok", "metadata": ocObj{"files": []ocObj{
			{"filePath": "~/outside.txt"}, {"filePath": "~other/secret.txt"}, {"filePath": "file:///etc/passwd"}, {"filePath": filepath.Join(repoB, "secret.go")}, {"filePath": repoA + "/sublink/../private.go"},
		}}}},
		ocObj{"type": "tool", "callID": "c3", "tool": "bash", "state": ocObj{"status": "error", "input": ocObj{"command": "x"}, "error": "SECRET-ERROR"}})
	r.exec(`INSERT INTO message VALUES ('ses_pol-fail', 'ses_pol', ?, ?, ?)`, r.at+900, r.at+905, ocJSON(ocObj{
		"role": "assistant", "parentID": "ses_pol-u1", "modelID": "m", "providerID": "fake", "path": ocObj{"cwd": repoA},
		"error": ocObj{"name": "APIError", "data": ocObj{"message": "SECRET-CALL-ERROR"}}, "time": ocObj{"created": r.at + 900},
	}))
	content := []string{"gen_ai.completion", "gen_ai.tool.call.arguments", "gen_ai.tool.call.result", "opencode.tool.files", "opencode.tool.title", "opencode.error.message"}
	var fullKeys []string
	for _, tc := range []struct{ prompts, tools bool }{{true, true}, {true, false}, {false, true}, {false, false}} {
		c := newOCCapture(t)
		st := singleProjectRoutingState(time.Now(), "acc1", "org-a", "project-a", "github.com/org-a/app", tc.prompts, tc.tools)
		sum, err := r.upload(st, c, nil)
		if err != nil || sum.SentSessions != 1 {
			t.Fatalf("prompts=%v tools=%v: %v, sent %d, skipped %v", tc.prompts, tc.tools, err, sum.SentSessions, sum.SkippedSessions)
		}
		sent := c.sent("project-a")
		for k, on := range map[string]bool{"SECRET-PROMPT": tc.prompts, "SECRET-TITLE": tc.prompts, "REPLY-SECRET": tc.prompts, "SECRET-CONTENT": tc.tools, "SECRET-RESULT": tc.tools, "SECRET-TOOLTITLE": tc.tools, "SECRET-ERROR": tc.tools, "SECRET-CALL-ERROR": tc.prompts && tc.tools} {
			if strings.Contains(sent, k) != on {
				t.Errorf("prompts=%v tools=%v: %s sent = %v", tc.prompts, tc.tools, k, !on)
			}
		}
		if got := touchedPaths(c.logs["project-a"]); !slices.EqualFunc(got, [][]string{{"app.go"}}, slices.Equal) {
			t.Errorf("prompts=%v tools=%v: touched = %v", tc.prompts, tc.tools, got)
		}
		for _, s := range c.spans["project-a"] {
			if !hasHistoricalBool(s.Attributes) {
				t.Errorf("span %s without terma.session.historical", s.Name)
			}
		}
		keys := spanKeys(c.spans["project-a"])
		switch {
		case tc.prompts && tc.tools:
			fullKeys = keys
			for _, k := range []string{"opencode.call.id", "opencode.message.id", "opencode.parent_message.id", "gen_ai.usage.input_tokens", "gen_ai.usage.total_cost", "opencode.tool.status", "opencode.tool.output_bytes", "gen_ai.tool.call.id", "opencode.version", "opencode.completion.length"} {
				if !slices.Contains(keys, k) {
					t.Errorf("full policy dropped %s", k)
				}
			}
		case !tc.prompts && !tc.tools:
			want := slices.DeleteFunc(slices.Clone(fullKeys), func(k string) bool { return slices.Contains(content, k) })
			if !slices.Equal(keys, want) {
				t.Errorf("metadata_only keys = %v, want %v", keys, want)
			}
		}
	}
}

func TestOpenCodeHistoryMultiOrgRoutingSubagentsForksAndLiveOverlap(t *testing.T) {
	for _, planFirst := range []bool{false, true} {
		t.Run(fmt.Sprint("planFirst=", planFirst), func(t *testing.T) {
			r := newOCRig(t)
			repoA := initTestGitRepo(t, "https://github.com/org-a/app.git")
			repoB := initTestGitRepo(t, "https://github.com/org-b/secret.git")
			r.v1("ses_moved", "", repoA, "Moved title")
			r.turn("ses_moved", "1", repoA, "PROMPT-ONE")
			r.turn("ses_moved", "2", repoB, "PROMPT-TWO")
			r.exec(`INSERT INTO session_v2 VALUES ('ses_v2mv', 'p', NULL, NULL, NULL, 's', ?, 'V2 moved', '2.4.4', ?, ?, NULL, NULL, NULL)`, repoB, r.at, r.at+1)
			r.exec(`INSERT INTO session_message VALUES ('msg_1', 'ses_v2mv', 'user', 1, ?, ?, '{"text":"V2-ONE"}')`, r.at+10, r.at+10)
			r.exec(`INSERT INTO session_message VALUES ('msg_2', 'ses_v2mv', 'location-switched', 2, ?, ?, ?)`, r.at+20, r.at+20, ocJSON(ocObj{"location": ocObj{"directory": repoB}, "previous": ocObj{"location": ocObj{"directory": repoA}}}))
			r.exec(`INSERT INTO session_message VALUES ('msg_3', 'ses_v2mv', 'user', 3, ?, ?, '{"text":"V2-TWO"}')`, r.at+30, r.at+30)
			r.v1("ses_dad", "", repoA, "Dad")
			r.turn("ses_dad", "1", repoA, "DAD-PROMPT", ocObj{"type": "tool", "callID": "t1", "tool": "task", "state": ocObj{"status": "completed", "input": ocObj{}, "output": "done", "metadata": ocObj{"sessionId": "ses_kid"}}})
			r.v1("ses_kid", "ses_dad", repoA, "Kid")
			r.turn("ses_kid", "1", repoA, "KID-PROMPT")
			r.v1("ses_held", "", repoA, "Held")
			r.turn("ses_held", "1", repoA, "HELD-PROMPT")
			r.v1("ses_heldkid", "ses_held", repoA, "Held kid")
			r.turn("ses_heldkid", "1", repoA, "HELDKID-PROMPT")
			r.exec(`INSERT INTO session_v2 VALUES ('ses_busy', 'p', NULL, NULL, NULL, 's', ?, 'Busy', '2.4.4', ?, ?, ?, NULL, NULL)`, repoA, r.at, r.at+1, time.Now().Add(-time.Minute).UnixMilli())
			r.exec(`INSERT INTO session_message VALUES ('msg_b1', 'ses_busy', 'user', 1, ?, ?, '{"text":"BUSY-PROMPT"}')`, r.at+10, r.at+10)
			broken := filepath.Join(r.dataDir, "opencode-broken.db")
			if err := os.WriteFile(broken, []byte("this is not sqlite but long enough to look like a file"), 0o600); err != nil {
				t.Fatal(err)
			}

			held := NewHeldSet()
			held.Add("opencode", "ses_held")
			c := newOCCapture(t)
			var plan *UploadPlan
			sum, err := r.upload(twoOrgState(time.Now(), false), c, func(o *Options) {
				o.PlanFirst = planFirst
				o.Holdings = stubHoldings{heldByProject: map[string]HeldSet{"project-a": held}}
				o.Progress = func(ev ProgressEvent) {
					if ev.Kind == ProgressPlan {
						plan = ev.Plan
					}
				}
			})
			if err != nil {
				t.Fatal(err)
			}
			a, b := c.sent("project-a"), c.sent("project-b")
			checkSent(t, a, []string{"PROMPT-ONE", "V2-ONE", "DAD-PROMPT", "KID-PROMPT"}, []string{"PROMPT-TWO", "V2-TWO", "HELD-PROMPT", "HELDKID-PROMPT", "BUSY-PROMPT", "Moved title", "V2 moved"})
			checkSent(t, b, []string{"PROMPT-TWO", "V2-TWO"}, []string{"PROMPT-ONE", "V2-ONE", "Moved title", "V2 moved"})
			if sum.SkippedSessions[SkipAlreadyHeld] != 2 || sum.SkippedSessions[SkipActive] != 1 || sum.SkippedSessions[SkipUnreadable] != 1 {
				t.Errorf("skipped = %v", sum.SkippedSessions)
			}
			kidLinked := false
			for _, l := range c.logs["project-a"] {
				if strings.Contains(l.String(), "KID-PROMPT") {
					kidLinked = strings.Contains(l.String(), `"ses_dad"`)
				}
			}
			if !kidLinked {
				t.Errorf("a subagent uploaded after its parent must name it")
			}
			if planFirst && (plan == nil || plan.Sessions == 0 || plan.SourceBytes != 0 || plan.EstimatedBytes != 0 && plan.Records == 0) {
				t.Errorf("plan = %+v", plan)
			}
		})
	}
}

func TestOpenCodeHistoryTimeoutsSkipOneRouteAndCancelStops(t *testing.T) {
	r := newOCRig(t)
	repoA := initTestGitRepo(t, "https://github.com/org-a/app.git")
	repoB := initTestGitRepo(t, "https://github.com/org-b/secret.git")
	r.v1("ses_a", "", repoA, "A")
	r.turn("ses_a", "1", repoA, "ROUTE-A")
	r.v1("ses_b", "", repoB, "B")
	r.turn("ses_b", "1", repoB, "ROUTE-B")
	for _, planFirst := range []bool{false, true} {
		c := newOCCapture(t)
		timeout := &url.Error{Op: "Post", URL: "https://x", Err: context.DeadlineExceeded}
		sum, err := r.upload(twoOrgState(time.Now(), false), c, func(o *Options) {
			o.PlanFirst = planFirst
			o.Holdings = stubHoldings{errByProject: map[string]error{"project-a": timeout}}
		})
		if err != nil || sum.Interrupted || sum.SkippedSessions[SkipHoldingsFailed] != 1 || !strings.Contains(c.sent("project-b"), "ROUTE-B") {
			t.Errorf("planFirst=%v: an HTTP timeout must skip only its route: %v %v %v", planFirst, err, sum.Interrupted, sum.SkippedSessions)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	opts := uploadOpts(t.TempDir(), twoOrgState(time.Now(), false), newOCCapture(t).srv, time.Now(), &cancelingStatter{HistorySource: r.src, cancel: cancel})
	opts.Filter, opts.ConsentFor, opts.PlanFirst = r.filter, selectedAgents("opencode"), true
	sum, err := Upload(ctx, opts)
	if !errors.Is(err, context.Canceled) || !sum.Interrupted {
		t.Errorf("a canceled stat must interrupt: %v %v", err, sum.Interrupted)
	}
}

type cancelingStatter struct {
	agents.HistorySource
	cancel func()
}

func (c *cancelingStatter) StatHistorySession(ctx context.Context, f agents.HistoryFile, comp []agents.HistoryFile) (agents.HistorySessionSnapshot, error) {
	c.cancel()
	return c.HistorySource.(agents.HistorySessionStatter).StatHistorySession(ctx, f, comp)
}

func TestOpenCodeParentRequiresSameEnrollment(t *testing.T) {
	for _, same := range []bool{false, true} {
		t.Run(fmt.Sprint("same=", same), func(t *testing.T) {
			r := newOCRig(t)
			repo := initTestGitRepo(t, confRemoteA)
			parentRepo := repo
			if !same {
				parentRepo = initTestGitRepo(t, confRemoteC)
			}
			r.v1("ses_parent", "", parentRepo, "Parent")
			r.turn("ses_parent", "1", parentRepo, "PARENT_PROMPT")
			r.at += 24 * 60 * 60 * 1000
			r.v1("ses_child", "ses_parent", repo, "Child")
			r.turn("ses_child", "1", repo, "CHILD_PROMPT")
			c := newOCCapture(t)
			sum, err := r.upload(twoOrgState(time.Now(), false), c, func(o *Options) {
				o.Since = time.Now().Add(-36 * time.Hour)
				o.Holdings = holdingsFunc(func(_ context.Context, _ routing.Project, ids []string) (HeldSet, error) {
					if slices.Contains(ids, "ses_parent") != same {
						t.Errorf("lookup %v", ids)
					}
					return NewHeldSet(), nil
				})
			})
			if err != nil || sum.SentSessions != 1 {
				t.Fatalf("%+v err=%v", sum, err)
			}
			checkSent(t, c.sent("project-a"), []string{"CHILD_PROMPT"}, []string{"PARENT_PROMPT", "ses_parent"})
		})
	}
}
