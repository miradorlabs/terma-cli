package history

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/builtin"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/relay"
	"github.com/miradorlabs/terma-cli/internal/relay/shape"
)

var copilotT0 = time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)

type copilotJournal struct {
	lines []string
	at    time.Time
}

func (j *copilotJournal) ev(typ string, data map[string]any, agentID ...string) *copilotJournal {
	j.at = j.at.Add(time.Second)
	m := map[string]any{"type": typ, "id": typ + "-" + j.at.Format("150405"), "timestamp": j.at.Format(time.RFC3339Nano), "data": data}
	if len(agentID) > 0 {
		m["agentId"] = agentID[0]
	}
	b, _ := json.Marshal(m)
	j.lines = append(j.lines, string(b))
	return j
}

func copilotStart(id, cwd string) *copilotJournal {
	j := &copilotJournal{at: copilotT0}
	return j.ev("session.start", map[string]any{"sessionId": id, "copilotVersion": "1.0.118", "context": map[string]any{"cwd": cwd}})
}

func (j *copilotJournal) git(cwd, repo, host string) *copilotJournal {
	d := map[string]any{"cwd": cwd, "gitRoot": cwd, "repository": repo, "hostType": "github", "branch": "main"}
	if host != "" {
		d["repositoryHost"] = host
	}
	if strings.Contains(host, "azure") {
		d["hostType"] = "ado"
	}
	return j.ev("session.context_changed", d)
}

func (j *copilotJournal) turn(id, inter, prompt, reply string) *copilotJournal {
	call := inter + "-call"
	j.ev("user.message", map[string]any{"content": prompt, "messageId": inter + "-msg", "interactionId": inter})
	j.ev("assistant.turn_start", map[string]any{"interactionId": inter})
	j.ev("session.usage_record", map[string]any{"apiCallIdFromUsageId": true, "usage": map[string]any{"accounting": map[string]any{"sourceSessionId": id, "sequence": len(j.lines), "usageId": call},
		"model": "claude-sonnet-4", "initiator": "user", "inputTokens": 10, "outputTokens": 2, "duration": 5}})
	return j.ev("assistant.message", map[string]any{"messageId": call, "originatingMessageId": inter + "-msg", "model": "claude-sonnet-4", "content": reply, "interactionId": inter, "apiCallId": call})
}

func (j *copilotJournal) tool(id, name string, args any, complete map[string]any) *copilotJournal {
	j.ev("tool.execution_start", map[string]any{"toolCallId": id, "toolName": name, "arguments": args})
	complete["toolCallId"] = id
	return j.ev("tool.execution_complete", complete)
}

func copilotSession(t *testing.T, home, id string, j *copilotJournal, ws map[string]any, mod time.Time) {
	t.Helper()
	dir := filepath.Join(home, "session-state", id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	ws["id"] = id
	b, _ := json.Marshal(ws)
	for name, body := range map[string]string{"events.jsonl": strings.Join(j.lines, "\n") + "\n", "workspace.yaml": string(b)} {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, mod, mod); err != nil {
			t.Fatal(err)
		}
	}
}

func copilotSource(t *testing.T) agents.HistorySource {
	t.Helper()
	for _, s := range builtin.Agents("").With[agents.HistorySource]() {
		if s.SourceSystem() == "copilot" {
			return s
		}
	}
	t.Fatal("copilot is not a history source")
	return nil
}

func copilotSegments(t *testing.T, id string) []agents.HistorySegment {
	t.Helper()
	src := copilotSource(t)
	files, err := src.DiscoverHistory(context.Background(), agents.HistoryDiscoverOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var segs []agents.HistorySegment
	for _, f := range files {
		if f.SessionID != id {
			continue
		}
		if err := src.ReadHistory(context.Background(), f, agents.HistoryReadOptions{IncludeSupplemental: true}, func(s agents.HistorySegment) error {
			segs = append(segs, s)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	return segs
}

func TestCopilotHistoryFollowsTheProjectsContentPolicy(t *testing.T) {
	home := t.TempDir()
	t.Setenv("COPILOT_HOME", home)
	repo := initTestGitRepo(t, "https://github.com/org-a/app.git")
	const id = "c0c0c0c0-0000-4000-8000-000000000001"
	j := copilotStart(id, repo).git(repo, "org-a/app", "github.com").turn(id, "i1", "SECRET-PROMPT", "SECRET-REPLY")
	j.tool("t-edit", "edit", map[string]any{"path": filepath.Join(repo, "kept.go"), "old_str": "SECRET-OLD", "new_str": "SECRET-NEW"}, map[string]any{"success": true, "result": map[string]any{"content": "SECRET-RESULT"}})
	j.tool("t-out", "create", map[string]any{"path": "/etc/elsewhere.conf", "file_text": "x"}, map[string]any{"success": true})
	j.tool("t-home", "create", map[string]any{"path": "~/notes.txt", "file_text": "x"}, map[string]any{"success": true})
	j.tool("t-up", "create", map[string]any{"path": "sublink/../private.go", "file_text": "x"}, map[string]any{"success": true})
	j.tool("t-bash", "bash", map[string]any{"command": "SECRET-COMMAND"}, map[string]any{"success": true, "shellExecution": map[string]any{"exitCode": 1}})
	j.tool("t-skill", "skill", map[string]any{"skill": "SECRET-SKILL"}, map[string]any{"success": true})
	j.tool("t-mcp", "github-mcp-server/get_issue", map[string]any{"q": "SECRET-MCP"}, map[string]any{"success": false, "error": map[string]any{"code": "denied"}})
	copilotSession(t, home, id, j, map[string]any{"cwd": repo, "name": "SECRET-TITLE"}, copilotT0.Add(time.Hour))
	segs := copilotSegments(t, id)
	if len(segs) != 1 {
		t.Fatalf("segments = %d", len(segs))
	}
	stamp := relay.StampOptions{ProjectID: "p1", Version: "test", Checkout: relay.CheckoutInfo{Origin: "github.com/org-a/app", Remote: "https://github.com/org-a/app", Root: repo, Cwd: repo}}
	filter := relay.NewContentFilter(builtin.Agents("").With[shape.Capturer]())
	for _, tc := range []struct {
		name                 string
		prompts, toolContent bool
	}{{"metadata only", false, false}, {"prompts only", true, false}, {"tool content only", false, true}, {"everything", true, true}} {
		t.Run(tc.name, func(t *testing.T) {
			if _, unclassified := filter.FilterTraces(proto.CloneOf(segs[0].NativeTraces), tc.prompts, tc.toolContent); len(unclassified) != 0 {
				t.Errorf("unclassified keys: %v", unclassified)
			}
			prepared, n := PrepareSegment(segs[0], filter, config.Policy{Mode: config.ModeRepo, IncludePrompts: tc.prompts, IncludeToolContent: tc.toolContent}, stamp)
			tb, _ := proto.Marshal(prepared.Traces)
			lb, _ := proto.Marshal(prepared.Logs)
			text := string(tb) + string(lb)
			for _, s := range []string{"SECRET-PROMPT", "SECRET-REPLY", "SECRET-TITLE"} {
				if strings.Contains(text, s) != tc.prompts {
					t.Errorf("%s sent = %v", s, !tc.prompts)
				}
			}
			for _, s := range []string{"SECRET-OLD", "SECRET-RESULT", "SECRET-COMMAND", "SECRET-SKILL", "SECRET-MCP"} {
				if strings.Contains(text, s) != tc.toolContent {
					t.Errorf("%s sent = %v", s, !tc.toolContent)
				}
			}
			for _, s := range []string{"kept.go", "terma.files.touched", "gen_ai.usage.input_tokens", "process.exit.code", "github-mcp-server", "denied", "invoke_agent", "terma.session.historical"} {
				if !strings.Contains(text, s) {
					t.Errorf("%s did not survive", s)
				}
			}
			for _, s := range []string{"elsewhere.conf", "notes.txt", "private.go"} {
				if strings.Contains(string(lb), s) {
					t.Errorf("%s left as a touched file", s)
				}
			}
			if n < 10 {
				t.Errorf("only %d records left", n)
			}
		})
	}
}

func copilotGitInit(t *testing.T, dir, remote string) {
	t.Helper()
	for _, args := range [][]string{{"init", "-q", dir}, {"-C", dir, "remote", "add", "origin", remote}} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
}

func TestCopilotHistoryTwoOrgUploadRoutingHoldingsAndResume(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("COPILOT_HOME", filepath.Join(home, ".copilot"))
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	old := now.Add(-3 * time.Hour)
	repoA, repoB := filepath.Join(home, "repo-a"), filepath.Join(home, "repo-b")
	copilotGitInit(t, repoA, "https://github.com/org-a/app.git")
	copilotGitInit(t, repoB, "https://github.com/org-b/secret.git")
	gone, scratch := filepath.Join(home, "deleted-worktree"), filepath.Join(home, "scratch")
	if err := os.MkdirAll(scratch, 0o755); err != nil {
		t.Fatal(err)
	}
	ids := map[string]string{}
	session := func(key string, j *copilotJournal, ws map[string]any) {
		id := "c0c0c0c0-0000-4000-8000-0000000000" + key
		ids[key] = id
		copilotSession(t, filepath.Join(home, ".copilot"), id, j, ws, old)
	}
	id := func(key string) string { return "c0c0c0c0-0000-4000-8000-0000000000" + key }
	session("0a", copilotStart(id("0a"), repoA).git(repoA, "org-a/app", "github.com").turn(id("0a"), "a", "SECRET-A", "r"), map[string]any{"cwd": repoA, "name": "TITLE-A"})
	session("0b", copilotStart(id("0b"), repoB).git(repoB, "org-b/secret", "github.com").turn(id("0b"), "b", "SECRET-B", "r"), map[string]any{"cwd": repoB})
	session("0c", copilotStart(id("0c"), gone+"-ado").git(gone+"-ado", "org-a/proj/app", "ssh.dev.azure.com").turn(id("0c"), "c", "SECRET-ADO", "r"), map[string]any{})
	session("0d", copilotStart(id("0d"), gone).git(gone, "org-b/secret", "github.com").turn(id("0d"), "d", "SECRET-GONE", "r"), map[string]any{})
	session("0e", copilotStart(id("0e"), gone+"-legacy").git(gone+"-legacy", "org-a/app", "").turn(id("0e"), "e", "SECRET-LEGACY", "r"), map[string]any{})
	session("0f", copilotStart(id("0f"), repoA).git(repoA, "org-a/app", "").turn(id("0f"), "f", "SECRET-REUSE", "r"), map[string]any{})
	session("10", copilotStart(id("10"), scratch).ev("session.context_changed", map[string]any{"cwd": scratch}).turn(id("10"), "g", "SECRET-SCRATCH", "r"), map[string]any{})
	session("11", copilotStart(id("11"), repoA).git(repoA, "org-a/app", "github.com").turn(id("11"), "h", "SECRET-HELD", "r"), map[string]any{})
	session("12", copilotStart(id("12"), repoA).git(repoA, "org-a/app", "github.com").turn(id("12"), "m1", "MULTI-A", "r").git(repoB, "org-b/secret", "github.com").turn(id("12"), "m2", "MULTI-B", "r"),
		map[string]any{"cwd": repoB, "name": "MULTI-TITLE"})
	fork := copilotStart(id("13"), repoA).git(repoA, "org-a/app", "github.com").turn(id("13"), "pre", "FORK-PRE", "r")
	fork.ev("session.info", map[string]any{"infoType": "fork", "message": "Forked from \"TITLE-A\" (" + id("0a") + ") as \"TITLE-A (fork)\" (" + id("13") + ")."})
	session("13", fork.turn(id("13"), "post", "FORK-OWN", "r"), map[string]any{"cwd": repoA, "name": "FORK-TITLE"})
	gitlab := filepath.Join(home, "gitlab")
	copilotGitInit(t, gitlab, "https://gitlab.com/org-a/lab.git")
	session("14", copilotStart(id("14"), gitlab).ev("session.context_changed", map[string]any{"cwd": gitlab, "gitRoot": gitlab, "branch": "main"}).turn(id("14"), "gl", "GITLAB-TURN", "r"), map[string]any{})
	unsettled := filepath.Join(home, "unsettled")
	if err := os.MkdirAll(unsettled, 0o755); err != nil {
		t.Fatal(err)
	}
	session("15", copilotStart(id("15"), unsettled).ev("session.context_changed", map[string]any{"cwd": unsettled, "pendingGitContext": true}).turn(id("15"), "u", "SECRET-UNSETTLED", "r"), map[string]any{})
	copilotGitInit(t, scratch, "https://github.com/org-a/app.git")
	copilotGitInit(t, unsettled, "https://github.com/org-a/app.git")

	for _, planFirst := range []bool{false, true} {
		srv, sent := captureServer(t)
		st := twoOrgState(now, true)
		st.Projects[0].Policy.Repositories = append(st.Projects[0].Policy.Repositories, "ssh.dev.azure.com/v3/org-a/proj/app", "gitlab.com/org-a/lab")
		opts := uploadOpts(t.TempDir(), st, srv, now, copilotSource(t))
		opts.ConsentFor = selectedAgents("copilot")
		opts.PlanFirst = planFirst
		held := NewHeldSet()
		held.Add("copilot", ids["11"])
		opts.Holdings = stubHoldings{heldByProject: map[string]HeldSet{"project-a": held}}
		sum, err := Upload(context.Background(), opts)
		if err != nil {
			t.Fatal(err)
		}
		got := sent()
		checkSent(t, got["project-a"], []string{"SECRET-A", "TITLE-A", "SECRET-ADO", "MULTI-A", "FORK-OWN", "GITLAB-TURN"},
			[]string{"SECRET-B", "SECRET-GONE", "SECRET-LEGACY", "SECRET-REUSE", "SECRET-SCRATCH", "SECRET-UNSETTLED", "SECRET-HELD", "MULTI-B", "MULTI-TITLE", "FORK-PRE", "FORK-TITLE"})
		checkSent(t, got["project-b"], []string{"SECRET-B", "SECRET-GONE", "MULTI-B"}, []string{"SECRET-A", "SECRET-LEGACY", "MULTI-A", "MULTI-TITLE", "SECRET-SCRATCH", "SECRET-UNSETTLED"})
		checkSent(t, got["project-p"], nil, []string{"SECRET-LEGACY", "SECRET-REUSE", "SECRET-SCRATCH", "SECRET"})
		if n := sum.SkippedSegments[SkipOriginMismatch] + sum.SkippedSessions[SkipOriginMismatch]; n != 4 {
			t.Errorf("plan first %v: origin mismatches = %d (%+v %+v), want legacy, reuse, scratch and unsettled", planFirst, n, sum.SkippedSessions, sum.SkippedSegments)
		}
		if sum.SkippedSessions[SkipAlreadyHeld] != 1 {
			t.Errorf("plan first %v: already held = %+v", planFirst, sum.SkippedSessions)
		}
	}
}

func TestCopilotHistoryResumeTrimsAPostInterruptRename(t *testing.T) {
	home := t.TempDir()
	t.Setenv("COPILOT_HOME", home)
	repo := initTestGitRepo(t, "https://github.com/org-a/app.git")
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	const id = "c0c0c0c0-0000-4000-8000-0000000000aa"
	interrupted := now.Add(-5 * time.Hour)
	copilotSession(t, home, id, copilotStart(id, repo).git(repo, "org-a/app", "github.com").turn(id, "i1", "RESUMED-PROMPT", "r"), map[string]any{"cwd": repo, "name": "RENAMED-LATER"}, now.Add(-3*time.Hour))
	stateDir := t.TempDir()
	rs := NewRouteState("acc1", "default", "enr-a", "project-a")
	rs.MarkInProgress("copilot", id, interrupted, 1, 10, interrupted)
	if err := SaveState(stateDir, rs); err != nil {
		t.Fatal(err)
	}
	srv, sent := captureServer(t)
	opts := uploadOpts(stateDir, twoOrgState(now, false), srv, now, copilotSource(t))
	opts.ConsentFor = selectedAgents("copilot")
	if _, err := Upload(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
	checkSent(t, sent()["project-a"], []string{"RESUMED-PROMPT"}, []string{"RENAMED-LATER"})
}

func TestCwdResolverCacheKeyIsolatesRoutingFlags(t *testing.T) {
	repo := initTestGitRepo(t, "https://github.com/org-a/app.git")
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	plain := agents.HistorySegment{Cwd: repo}
	unverified := agents.HistorySegment{Cwd: repo, UnverifiedRepo: true}
	outside := agents.HistorySegment{Cwd: repo, ExpectedOutsideGit: true}
	want := map[bool]string{false: SkipOriginMismatch, true: ""}
	for _, order := range [][]agents.HistorySegment{{plain, unverified, outside}, {outside, unverified, plain}, {unverified, plain, outside}} {
		r := newCwdResolver(twoOrgState(now, true), "https://auth.example.com", false, "", "", now)
		for _, seg := range order {
			target, ok, reason := r.resolve(context.Background(), seg)
			isPlain := !seg.UnverifiedRepo && !seg.ExpectedOutsideGit
			if ok != isPlain || reason != want[isPlain] || isPlain && target.Project.ProjectID != "project-a" {
				t.Errorf("unverified=%v outside=%v: ok=%v reason=%q project=%q", seg.UnverifiedRepo, seg.ExpectedOutsideGit, ok, reason, target.Project.ProjectID)
			}
		}
	}
	gone := filepath.Join(t.TempDir(), "gone")
	r := newCwdResolver(twoOrgState(now, true), "https://auth.example.com", false, "", "", now)
	if _, ok, reason := r.resolve(context.Background(), agents.HistorySegment{Cwd: gone, FallbackRepoURL: "https://github.com/org-a/app", UnverifiedRepo: true}); ok || reason != SkipOriginMismatch {
		t.Errorf("deleted unverified checkout: ok=%v reason=%q", ok, reason)
	}
	if _, ok, _ := r.resolve(context.Background(), agents.HistorySegment{Cwd: gone, FallbackRepoURL: "https://github.com/org-a/app"}); !ok {
		t.Error("deleted verified checkout no longer routes by its recorded repository")
	}
}

func copilotScope(tag string, spans, pad int) *tracepb.ScopeSpans {
	ss := &tracepb.ScopeSpans{Scope: &commonpb.InstrumentationScope{Name: "github.copilot"}}
	for i := range spans {
		ss.Spans = append(ss.Spans, &tracepb.Span{TraceId: make([]byte, 16), SpanId: []byte{1, 2, 3, 4, 5, 6, 7, byte(i + 1)}, Name: tag,
			Attributes: []*commonpb.KeyValue{{Key: "pad", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: strings.Repeat("x", pad)}}}}})
	}
	return ss
}

func TestTraceChunkerInteractionAtomicity(t *testing.T) {
	res := &resourcepb.Resource{Attributes: []*commonpb.KeyValue{{Key: "service.name", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "github-copilot"}}}}}
	for _, tc := range []struct {
		name     string
		maxBytes int
		scopes   []*tracepb.ScopeSpans
		chunks   int
		split    bool
	}{
		{"one scope near the target", MaxRequestBytes, []*tracepb.ScopeSpans{copilotScope("a", 50, 10000)}, 1, false},
		{"two scopes that fit together", MaxRequestBytes, []*tracepb.ScopeSpans{copilotScope("a", 30, 8000), copilotScope("b", 30, 8000)}, 1, false},
		{"two scopes that do not fit together", MaxRequestBytes, []*tracepb.ScopeSpans{copilotScope("a", 40, 8000), copilotScope("b", 40, 8000)}, 2, false},
		{"request limit below the target", 300 << 10, []*tracepb.ScopeSpans{copilotScope("a", 20, 8000), copilotScope("b", 20, 8000)}, 2, false},
		{"one scope above the target that fits a request", MaxRequestBytes, []*tracepb.ScopeSpans{copilotScope("a", 5, 1000), copilotScope("big", 75, 8000), copilotScope("c", 5, 1000)}, 3, false},
		{"one scope above the request limit", 1 << 20, []*tracepb.ScopeSpans{copilotScope("a", 5, 1000), copilotScope("big", 150, 8000)}, 4, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			target := min(TargetChunkBytes, tc.maxBytes)
			var got []*tracepb.TracesData
			c := newTraceChunker(tc.maxBytes, target, func(ch Chunk) error {
				var td tracepb.TracesData
				if err := proto.Unmarshal(ch.Body, &td); err != nil {
					t.Fatal(err)
				}
				if len(ch.Body) > tc.maxBytes || len(ch.Body) > target && len(td.GetResourceSpans()) > 1 {
					t.Errorf("chunk of %d bytes with %d scopes passes the %d target or the %d limit", len(ch.Body), len(td.GetResourceSpans()), target, tc.maxBytes)
				}
				got = append(got, &td)
				return nil
			})
			if err := c.add(&tracepb.TracesData{ResourceSpans: []*tracepb.ResourceSpans{{Resource: res, ScopeSpans: tc.scopes}}}); err != nil {
				t.Fatal(err)
			}
			if err := c.flush(); err != nil {
				t.Fatal(err)
			}
			inChunks := map[string]map[int]bool{}
			for i, td := range got {
				for _, rs := range td.GetResourceSpans() {
					for _, ss := range rs.GetScopeSpans() {
						for _, sp := range ss.GetSpans() {
							if inChunks[sp.GetName()] == nil {
								inChunks[sp.GetName()] = map[int]bool{}
							}
							inChunks[sp.GetName()][i] = true
						}
					}
				}
			}
			if len(got) != tc.chunks {
				t.Errorf("chunks = %d, want %d", len(got), tc.chunks)
			}
			for name, chunks := range inChunks {
				if len(chunks) > 1 && (!tc.split || name != "big") {
					t.Errorf("scope %s split across chunks %v", name, chunks)
				}
				if tc.split && name == "a" && chunks[1] {
					t.Error("the small scope shared a chunk with the oversized one")
				}
			}
		})
	}
}
