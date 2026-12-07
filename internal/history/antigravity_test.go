package history

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/builtin"
	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/sendas"
)

const (
	antigravitySessA      = "a0a0a0a0-0000-4000-8000-00000000000a"
	antigravitySessB      = "b0b0b0b0-0000-4000-8000-00000000000b"
	antigravitySessMulti  = "c0c0c0c0-0000-4000-8000-00000000000c"
	antigravityParentA    = "d0d0d0d0-0000-4000-8000-00000000000d"
	antigravityChildA     = "e0e0e0e0-0000-4000-8000-00000000000e"
	antigravityParentB    = "f0f0f0f0-0000-4000-8000-00000000000f"
	antigravityChildCross = "a1a1a1a1-0000-4000-8000-0000000000a1"
)

type antigravityRig struct {
	t        *testing.T
	home     string
	appData  string
	repoA    string
	repoB    string
	now      time.Time
	source   agents.HistorySource
	entries  [][]byte
	symlinks bool

	mu   sync.Mutex
	logs map[string][]*logspb.LogRecord
	srv  *httptest.Server
}

type antigravityTestWorkspace struct{ folder, repoURL string }

func newAntigravityRig(t *testing.T) *antigravityRig {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("T3CODE_HOME", filepath.Join(home, "t3"))
	r := &antigravityRig{t: t, home: home, appData: filepath.Join(home, ".gemini", "antigravity-cli"), now: time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC), logs: map[string][]*logspb.LogRecord{}}
	r.repoA = r.gitRepo("repo-a", "https://github.com/org-a/app.git")
	r.repoB = r.gitRepo("repo-b", "https://github.com/org-b/secret.git")
	for _, s := range builtin.Agents("").With[agents.HistorySource]() {
		if s.SourceSystem() == "antigravity" {
			r.source = s
		}
	}
	if r.source == nil {
		t.Fatal("no antigravity history source")
	}
	r.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		b, _ := io.ReadAll(req.Body)
		if req.URL.Path == otlpLogsPath {
			var ld logspb.LogsData
			if err := proto.Unmarshal(b, &ld); err != nil {
				t.Errorf("logs do not decode: %v", err)
			}
			r.mu.Lock()
			for _, rl := range ld.ResourceLogs {
				for _, sl := range rl.ScopeLogs {
					r.logs[req.Header.Get(sendas.ProjectHeader)] = append(r.logs[req.Header.Get(sendas.ProjectHeader)], sl.LogRecords...)
				}
			}
			r.mu.Unlock()
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(r.srv.Close)
	return r
}

func (r *antigravityRig) gitRepo(name, remote string) string {
	r.t.Helper()
	dir := filepath.Join(r.home, name)
	for _, args := range [][]string{{"init", "-q", dir}, {"-C", dir, "remote", "add", "origin", remote}} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			r.t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	return dir
}

func (r *antigravityRig) symlinkFixtures() {
	r.t.Helper()
	for _, dir := range []string{filepath.Join(r.repoB, "sub"), filepath.Join(r.home, "outside-notes")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			r.t.Fatal(err)
		}
	}
	for name, body := range map[string]string{filepath.Join(r.repoB, "private.go"): "x", filepath.Join(r.repoB, "secret.cfg"): "x", filepath.Join(r.repoA, "AGENTS.md"): "x"} {
		if err := os.WriteFile(name, []byte(body), 0o644); err != nil {
			r.t.Fatal(err)
		}
	}
	r.symlinks = true
	for link, target := range map[string]string{
		"sublink":       filepath.Join(r.repoB, "sub"),
		"notes":         filepath.Join(r.home, "outside-notes"),
		"CLAUDE.md":     "AGENTS.md",
		"shared-config": filepath.Join(r.repoB, "secret.cfg"),
		"dangling":      filepath.Join(r.repoA, "missing-target"),
	} {
		if err := os.Symlink(target, filepath.Join(r.repoA, link)); err != nil {
			r.symlinks = false
		}
	}
}

func antigravityJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func antigravityCall(name, path string) string {
	key := "Path"
	if name == "run_command" {
		key = "CommandLine"
	}
	return `{"name":"` + name + `","args":{"` + key + `":` + antigravityJSON(path) + `}}`
}

func (r *antigravityRig) session(id, tag string, calls ...string) {
	r.t.Helper()
	lines := []string{
		`{"step_index":0,"type":"USER_INPUT","created_at":"2026-11-27T10:00:00Z","content":"SECRET-PROMPT-` + tag + `"}`,
		`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-27T10:00:01Z","model":"m","tool_calls":[` + strings.Join(calls, ",") + `]}`,
	}
	step := 2
	for range calls {
		lines = append(lines, `{"step_index":`+antigravityJSON(step)+`,"source":"MODEL","type":"GENERIC","status":"DONE","created_at":"2026-11-27T10:00:02Z","content":"SECRET-RESULT-`+tag+`"}`)
		step++
	}
	lines = append(lines, `{"step_index":`+antigravityJSON(step)+`,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-11-27T10:00:03Z","model":"m","content":"SECRET-REPLY-`+tag+`"}`)
	path := filepath.Join(r.appData, "brain", id, ".system_generated", "logs", "transcript_full.jsonl")
	title := filepath.Join(r.appData, "annotations", id+".pbtxt")
	for _, dir := range []string{filepath.Dir(path), filepath.Dir(title)} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			r.t.Fatal(err)
		}
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(title, []byte(`title: "SECRET-TITLE-`+tag+`"`+"\n"), 0o644); err != nil {
		r.t.Fatal(err)
	}
	old := r.now.Add(-24 * time.Hour)
	if err := os.Chtimes(path, old, old); err != nil {
		r.t.Fatal(err)
	}
}

func (r *antigravityRig) summary(id, parentID, agentName string, workspaces ...antigravityTestWorkspace) {
	r.t.Helper()
	var s []byte
	for _, w := range workspaces {
		var ws, repo []byte
		ws = protowire.AppendTag(ws, 1, protowire.BytesType)
		ws = protowire.AppendString(ws, (&url.URL{Scheme: "file", Path: filepath.ToSlash(w.folder)}).String())
		repo = protowire.AppendTag(repo, 2, protowire.BytesType)
		repo = protowire.AppendString(repo, w.repoURL)
		ws = protowire.AppendTag(ws, 3, protowire.BytesType)
		ws = protowire.AppendBytes(ws, repo)
		s = protowire.AppendTag(s, 9, protowire.BytesType)
		s = protowire.AppendBytes(s, ws)
	}
	var meta, agent []byte
	if parentID != "" {
		meta = protowire.AppendTag(meta, 5, protowire.BytesType)
		meta = protowire.AppendString(meta, parentID)
	}
	agent = protowire.AppendTag(agent, 1, protowire.BytesType)
	agent = protowire.AppendString(agent, agentName)
	meta = protowire.AppendTag(meta, 8, protowire.BytesType)
	meta = protowire.AppendBytes(meta, agent)
	s = protowire.AppendTag(s, 17, protowire.BytesType)
	s = protowire.AppendBytes(s, meta)
	var entry []byte
	entry = protowire.AppendTag(entry, 1, protowire.BytesType)
	entry = protowire.AppendString(entry, id)
	entry = protowire.AppendTag(entry, 2, protowire.BytesType)
	entry = protowire.AppendBytes(entry, s)
	r.entries = append(r.entries, entry)
	var all []byte
	for _, e := range r.entries {
		all = protowire.AppendTag(all, 1, protowire.BytesType)
		all = protowire.AppendBytes(all, e)
	}
	if err := os.WriteFile(filepath.Join(r.appData, "jetbox_summaries_proto.pb"), all, 0o644); err != nil {
		r.t.Fatal(err)
	}
}

func (r *antigravityRig) upload(st routing.State, planFirst bool) Summary {
	r.t.Helper()
	r.mu.Lock()
	r.logs = map[string][]*logspb.LogRecord{}
	r.mu.Unlock()
	opts := uploadOpts(r.t.TempDir(), st, r.srv, r.now, r.source)
	opts.ConsentFor = selectedAgents("antigravity")
	opts.PlanFirst = planFirst
	sum, err := Upload(context.Background(), opts)
	if err != nil {
		r.t.Fatal(err)
	}
	return sum
}

func antigravityStr(lr *logspb.LogRecord, key string) (string, bool) {
	for _, kv := range lr.GetAttributes() {
		if kv.GetKey() == key {
			return kv.GetValue().GetStringValue(), true
		}
	}
	return "", false
}

func antigravityOf(records []*logspb.LogRecord, sessionID string) []*logspb.LogRecord {
	var out []*logspb.LogRecord
	for _, lr := range records {
		if id, _ := antigravityStr(lr, semconv.SessionIDKey); id == sessionID {
			out = append(out, lr)
		}
	}
	return out
}

func antigravityNamed(records []*logspb.LogRecord, name string) []*logspb.LogRecord {
	var out []*logspb.LogRecord
	for _, lr := range records {
		if lr.GetEventName() == name {
			out = append(out, lr)
		}
	}
	return out
}

func antigravityTouched(records []*logspb.LogRecord) []string {
	var out []string
	for _, lr := range antigravityNamed(records, semconv.TermaFilesTouchedEvent) {
		for _, kv := range lr.GetAttributes() {
			if kv.GetKey() == semconv.TermaFilesPathsKey {
				for _, v := range kv.GetValue().GetArrayValue().GetValues() {
					out = append(out, v.GetStringValue())
				}
			}
		}
	}
	slices.Sort(out)
	return out
}

func antigravityHas(records []*logspb.LogRecord, key string) bool {
	return slices.ContainsFunc(records, func(lr *logspb.LogRecord) bool { _, ok := antigravityStr(lr, key); return ok })
}

func TestAntigravityHistoryFollowsTheProjectsContentPolicy(t *testing.T) {
	r := newAntigravityRig(t)
	r.symlinkFixtures()
	edits := []string{"~/notes.txt", "~other/secret.txt", "file:///etc/passwd", filepath.Join(r.repoB, "secret.go"), "kept.go", "~$report.xlsx", "~/repo-a/in_home.go"}
	want := []string{"in_home.go", "kept.go", "~$report.xlsx"}
	if r.symlinks {
		edits = append(edits, "sublink/../private.go", "sublink/../deleted.go", "notes/2026/private.md", "CLAUDE.md", "shared-config", "dangling")
		want = append(want, "CLAUDE.md", "dangling", "shared-config")
	}
	var calls []string
	for _, p := range edits {
		calls = append(calls, antigravityCall("write_file", p))
	}
	calls = append(calls, antigravityCall("read_file", filepath.Join(r.repoB, "secret.go")))
	r.session(antigravitySessA, "A", calls...)
	r.summary(antigravitySessA, "", "", antigravityTestWorkspace{r.repoA, "https://github.com/org-a/app.git"})
	slices.Sort(want)
	for _, tc := range []struct{ prompts, tools bool }{{true, true}, {true, false}, {false, true}, {false, false}} {
		st := singleProjectRoutingState(r.now, "acc1", "org-a", "project-a", "github.com/org-a/app", tc.prompts, tc.tools)
		if sum := r.upload(st, true); sum.SentSessions != 1 {
			t.Fatalf("prompts=%v tools=%v: sent %d sessions: %+v", tc.prompts, tc.tools, sum.SentSessions, sum)
		}
		got := antigravityOf(r.logs["project-a"], antigravitySessA)
		name := map[bool]string{true: "+", false: "-"}
		label := "prompts" + name[tc.prompts] + " tools" + name[tc.tools]
		for what, on := range map[string]bool{
			"prompt text":    antigravityHas(antigravityNamed(got, semconv.TermaUserMessageEvent), semconv.TermaMessageTextKey) == tc.prompts,
			"reply":          (len(antigravityNamed(got, semconv.TermaAssistantMessageEvent)) > 0) == tc.prompts,
			"title":          (len(antigravityNamed(got, semconv.TermaSessionTitleEvent)) > 0) == tc.prompts,
			"tool arguments": antigravityHas(antigravityNamed(got, semconv.TermaToolCallEvent), semconv.GenAIToolCallArgumentsKey) == tc.tools,
			"tool results":   len(antigravityNamed(got, semconv.TermaToolResultEvent)) == 0,
			"tool calls":     len(antigravityNamed(got, semconv.TermaToolCallEvent)) == len(calls),
		} {
			if !on {
				t.Errorf("%s: %s does not follow the policy", label, what)
			}
		}
		if touched := antigravityTouched(got); !slices.Equal(touched, want) {
			t.Errorf("%s: files touched = %q, want %q", label, touched, want)
		}
	}
}

func TestAntigravityHistoryTwoOrgUploadRoutingAndParentIsolation(t *testing.T) {
	r := newAntigravityRig(t)
	r.symlinkFixtures()
	urlA, urlB := "https://github.com/org-a/app.git", "https://github.com/org-b/secret.git"
	wsA, wsB := antigravityTestWorkspace{r.repoA, urlA}, antigravityTestWorkspace{r.repoB, urlB}
	r.session(antigravitySessA, "A",
		antigravityCall("read_file", filepath.Join(r.repoB, "secret.go")),
		antigravityCall("write_file", filepath.Join(r.repoB, "secret.go")),
		antigravityCall("write_file", "~/notes.txt"),
		antigravityCall("write_file", "~other/secret.txt"),
		antigravityCall("write_file", "sublink/../private.go"),
		antigravityCall("write_file", "kept.go"),
		antigravityCall("run_command", "cat "+filepath.Join(r.repoB, "secret.go")))
	r.summary(antigravitySessA, "", "", wsA)
	if err := os.WriteFile(filepath.Join(r.repoB, "b.go"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	r.session(antigravitySessB, "B", antigravityCall("write_file", "b.go"))
	r.summary(antigravitySessB, "", "", wsB)
	r.session(antigravitySessMulti, "MULTI", antigravityCall("write_file", "m.go"))
	r.summary(antigravitySessMulti, "", "", wsA, antigravityTestWorkspace{r.repoB, urlA})
	r.session(antigravityParentA, "PA")
	r.summary(antigravityParentA, "", "", wsA)
	r.session(antigravityChildA, "CA")
	r.summary(antigravityChildA, antigravityParentA, "research", wsA)
	r.session(antigravityParentB, "PB")
	r.summary(antigravityParentB, "", "", wsB)
	r.session(antigravityChildCross, "CX")
	r.summary(antigravityChildCross, antigravityParentB, "research", wsA)

	for _, planFirst := range []bool{false, true} {
		sum := r.upload(twoOrgState(r.now, false), planFirst)
		if sum.SkippedSegments[SkipNoCwd]+sum.SkippedSessions[SkipNoCwd] != 1 {
			t.Errorf("plan first %v: no_cwd skips = %+v %+v, want the conflicting multi-root session", planFirst, sum.SkippedSessions, sum.SkippedSegments)
		}
		projectA, projectB := r.logs["project-a"], r.logs["project-b"]
		for project, ids := range map[string][]string{
			"project-a": {antigravitySessA, antigravityParentA, antigravityChildA, antigravityChildCross},
			"project-b": {antigravitySessB, antigravityParentB},
		} {
			for _, id := range []string{antigravitySessA, antigravitySessB, antigravitySessMulti, antigravityParentA, antigravityChildA, antigravityParentB, antigravityChildCross} {
				if got := len(antigravityOf(r.logs[project], id)) > 0; got != slices.Contains(ids, id) {
					t.Errorf("plan first %v: %s got %s = %v", planFirst, project, id, got)
				}
			}
		}
		a := antigravityOf(projectA, antigravitySessA)
		calls := antigravityNamed(a, semconv.TermaToolCallEvent)
		if len(calls) != 7 || !slices.ContainsFunc(calls, func(lr *logspb.LogRecord) bool {
			for _, kv := range lr.GetAttributes() {
				if b, _ := proto.Marshal(kv.GetValue()); kv.GetKey() == semconv.GenAIToolCallArgumentsKey && strings.Contains(string(b), "secret.go") {
					return true
				}
			}
			return false
		}) {
			t.Errorf("plan first %v: session A calls = %d, or lost the arguments naming repo B", planFirst, len(calls))
		}
		if len(antigravityNamed(a, semconv.TermaAssistantMessageEvent)) != 1 ||
			len(antigravityNamed(a, semconv.TermaSessionTitleEvent)) != 1 || !antigravityHas(antigravityNamed(a, semconv.TermaUserMessageEvent), semconv.TermaMessageTextKey) {
			t.Errorf("plan first %v: session A lost content", planFirst)
		}
		if n := len(antigravityNamed(a, semconv.TermaToolResultEvent)); n != 0 {
			t.Errorf("plan first %v: session A sent %d results of a batch that read and wrote repo B", planFirst, n)
		}
		for _, lr := range calls {
			if path, _ := antigravityStr(lr, semconv.GenAIToolNameKey); path == "run_command" {
				continue
			}
			for _, kv := range lr.GetAttributes() {
				if b, _ := proto.Marshal(kv.GetValue()); kv.GetKey() == semconv.GenAIToolCallArgumentsKey && strings.Contains(string(b), r.repoB) {
					t.Errorf("plan first %v: session A sent a path tool's arguments into repo B: %s", planFirst, b)
				}
			}
		}
		b := antigravityOf(projectB, antigravitySessB)
		if !antigravityHas(antigravityNamed(b, semconv.TermaToolCallEvent), semconv.GenAIToolCallArgumentsKey) || len(antigravityNamed(b, semconv.TermaToolResultEvent)) != 1 {
			t.Errorf("plan first %v: session B, writing its own repository, lost its tool arguments or result", planFirst)
		}
		if touched := antigravityTouched(projectA); !slices.Equal(touched, []string{"kept.go"}) {
			t.Errorf("plan first %v: project A files touched = %q, want kept.go alone", planFirst, touched)
		}
		if touched := antigravityTouched(projectB); !slices.Equal(touched, []string{"b.go"}) {
			t.Errorf("plan first %v: project B files touched = %q, want b.go alone", planFirst, touched)
		}
		for child, wantParent := range map[string]string{antigravityChildA: antigravityParentA, antigravityChildCross: ""} {
			starts := antigravityNamed(antigravityOf(projectA, child), semconv.TermaSessionStartEvent)
			if len(starts) != 1 {
				t.Fatalf("plan first %v: %s starts = %d", planFirst, child, len(starts))
			}
			parent, _ := antigravityStr(starts[0], semconv.TermaSessionParentIDKey)
			agent, _ := antigravityStr(starts[0], semconv.GenAIAgentNameKey)
			if parent != wantParent || (agent == "research") != (wantParent != "") {
				t.Errorf("plan first %v: %s parent %q agent %q, want parent %q", planFirst, child, parent, agent, wantParent)
			}
		}
	}
}
