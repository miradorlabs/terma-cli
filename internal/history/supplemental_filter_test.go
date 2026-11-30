package history

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/relay"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

func supplementalRecord(name string, ts time.Time, attrs map[string]string) *logspb.LogRecord {
	kvs := []*commonpb.KeyValue{{Key: semconv.SessionIDKey, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "s1"}}}}
	for _, k := range slices.Sorted(func(yield func(string) bool) {
		for k := range attrs {
			if !yield(k) {
				return
			}
		}
	}) {
		kvs = append(kvs, &commonpb.KeyValue{Key: k, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: attrs[k]}}})
	}
	ns := uint64(ts.UnixNano())
	return &logspb.LogRecord{TimeUnixNano: ns, ObservedTimeUnixNano: ns, EventName: name, Attributes: kvs}
}

func supplementalSegment(cwd string, ts time.Time, records ...*logspb.LogRecord) agents.HistorySegment {
	return agents.HistorySegment{
		SourceSystem: "agentx", SessionID: "s1", Cwd: cwd, RecordCount: len(records),
		SupplementalLogs: &logspb.LogsData{ResourceLogs: []*logspb.ResourceLogs{{ScopeLogs: []*logspb.ScopeLogs{{
			Scope: &commonpb.InstrumentationScope{Name: "terma-cli"}, LogRecords: records,
		}}}}},
	}
}

func preparedAttrs(p PreparedSegment) map[string]map[string]bool {
	out := map[string]map[string]bool{}
	for _, rl := range p.Logs.GetResourceLogs() {
		for _, sl := range rl.GetScopeLogs() {
			for _, lr := range sl.GetLogRecords() {
				keys := map[string]bool{}
				for _, kv := range lr.GetAttributes() {
					keys[kv.GetKey()] = true
				}
				out[lr.GetEventName()] = keys
			}
		}
	}
	return out
}

func TestSupplementalContentFollowsPolicy(t *testing.T) {
	ts := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	private := map[string]string{semconv.UserEmailKey: "dev@example.com", semconv.TermaRepositoryRootKey: "/made/up"}
	with := func(extra map[string]string) map[string]string {
		out := map[string]string{}
		for k, v := range private {
			out[k] = v
		}
		for k, v := range extra {
			out[k] = v
		}
		return out
	}
	seg := supplementalSegment("", ts,
		supplementalRecord(semconv.TermaSessionStartEvent, ts, with(nil)),
		supplementalRecord(semconv.TermaModelCallEvent, ts, with(nil)),
		supplementalRecord(semconv.TermaUserMessageEvent, ts, with(map[string]string{semconv.TermaMessageTextKey: "made-up prompt"})),
		supplementalRecord(semconv.TermaAssistantMessageEvent, ts, with(map[string]string{semconv.TermaMessageTextKey: "made-up reply"})),
		supplementalRecord(semconv.TermaSessionTitleEvent, ts, with(map[string]string{semconv.TermaSessionTitleKey: "made-up title"})),
		supplementalRecord(semconv.TermaToolCallEvent, ts, with(map[string]string{semconv.GenAIToolCallArgumentsKey: "made-up args"})),
		supplementalRecord(semconv.TermaToolResultEvent, ts, with(map[string]string{semconv.GenAIToolCallResultKey: "made-up result"})),
		supplementalRecord("terma.something.new", ts, with(nil)),
	)
	for _, prompts := range []bool{false, true} {
		for _, tools := range []bool{false, true} {
			pol := config.Policy{Mode: config.ModeRepo, IncludePrompts: prompts, IncludeToolContent: tools}
			prepared, _ := PrepareSegment(seg, nil, pol, relay.StampOptions{})
			got := preparedAttrs(prepared)
			label := map[bool]string{false: "-", true: "+"}
			name := "prompts" + label[prompts] + " tools" + label[tools]
			for kind, want := range map[string]bool{
				semconv.TermaSessionStartEvent:     true,
				semconv.TermaModelCallEvent:        true,
				semconv.TermaUserMessageEvent:      true,
				semconv.TermaToolCallEvent:         true,
				semconv.TermaAssistantMessageEvent: prompts,
				semconv.TermaSessionTitleEvent:     prompts,
				semconv.TermaToolResultEvent:       tools,
				"terma.something.new":              prompts && tools,
			} {
				if _, kept := got[kind]; kept != want {
					t.Errorf("%s: %s kept = %v, want %v", name, kind, kept, want)
				}
			}
			if kept := got[semconv.TermaUserMessageEvent][semconv.TermaMessageTextKey]; kept != prompts {
				t.Errorf("%s: prompt text kept = %v, want %v", name, kept, prompts)
			}
			if kept := got[semconv.TermaToolCallEvent][semconv.GenAIToolCallArgumentsKey]; kept != tools {
				t.Errorf("%s: tool arguments kept = %v, want %v", name, kept, tools)
			}
			for kind, keys := range got {
				if keys[semconv.UserEmailKey] != (prompts && tools) {
					t.Errorf("%s: %s user.email kept = %v", name, kind, keys[semconv.UserEmailKey])
				}
				if keys[semconv.TermaRepositoryRootKey] != tools {
					t.Errorf("%s: %s repository root kept = %v", name, kind, keys[semconv.TermaRepositoryRootKey])
				}
			}
		}
	}
}

func TestRoutesWithForFailsClosedOnLocalOrigins(t *testing.T) {
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	repoA := initTestGitRepo(t, "https://github.com/org-a/app.git")
	r := newCwdResolver(twoOrgState(now, true), "https://auth.example.com", false, "", "", now)
	fixedA, fixedP := r.routesWithFor(t.Context(), "enr-a"), r.routesWithFor(t.Context(), "enr-p")
	for _, tc := range []struct {
		name       string
		routes     func(cwd, fallbackRepoURL, origin string, outsideGit bool) bool
		origin     string
		outsideGit bool
		want       bool
	}{
		{"team a's repository", fixedA, "github.com/org-a/app", false, true},
		{"team b's repository", fixedA, "github.com/org-b/secret", false, false},
		{"an empty origin", fixedP, "", false, false},
		{"a local remote", fixedP, "file:///srv/app.git", false, false},
		{"outside git for personal", fixedP, "", true, true},
		{"outside git for team a", fixedA, "", true, false},
	} {
		if got := tc.routes("", "", tc.origin, tc.outsideGit); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
	dry := r.routesWithFor(t.Context(), "")
	if !dry(repoA, "", "github.com/org-a/app", false) || dry(repoA, "", "github.com/org-b/secret", false) {
		t.Error("dry-run routing did not follow the segment's own team")
	}
}

type consentingSource struct {
	stubHistorySource
}

func (consentingSource) ContentConsented(c hookrun.Consent) bool {
	return c.Global || slices.Contains(c.Agents, "agentx")
}

func TestHistorySendsNothingFromAnAgentNotSelectedForANonGlobalTeam(t *testing.T) {
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	repoA := initTestGitRepo(t, "https://github.com/org-a/repo-a.git")
	ts := now.Add(-3 * time.Hour)
	src := &consentingSource{stubHistorySource{
		source: "agentx",
		files:  []agents.HistoryFile{{SourceSystem: "agentx", SessionID: "s1", ModTime: ts}},
		segments: map[string][]agents.HistorySegment{"s1": {supplementalSegment(repoA, ts,
			supplementalRecord(semconv.TermaSessionStartEvent, ts, nil),
			supplementalRecord(semconv.TermaAssistantMessageEvent, ts, map[string]string{semconv.TermaMessageTextKey: "REPLY_SECRET"}),
		)}},
	}}
	for _, tc := range []struct {
		name     string
		global   bool
		dryRun   bool
		agents   func(call int) []string
		wantSent bool
		wantSkip string
	}{
		{"never selected", false, false, func(int) []string { return nil }, false, SkipNotSelected},
		{"never selected, dry run", false, true, func(int) []string { return nil }, false, SkipNotSelected},
		{"never selected, global team", true, false, func(int) []string { return nil }, true, ""},
		{"selected", false, false, func(int) []string { return []string{"agentx"} }, true, ""},
		{"deselected mid-upload", false, false, func(call int) []string {
			if call <= 2 {
				return []string{"agentx"}
			}
			return nil
		}, false, SkipPolicyChanged},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := singleTeamRoutingState(now, "acc1", "org-a", "team-a", "github.com/org-a/repo-a", true, true)
			if tc.global {
				st.Teams[0].Policy.Mode, st.Teams[0].Personal = config.ModeGlobal, true
			}
			var mu sync.Mutex
			var bodies []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				mu.Lock()
				bodies = append(bodies, string(body))
				mu.Unlock()
			}))
			defer srv.Close()
			opts := uploadOpts(t.TempDir(), st, srv, now, src)
			opts.DryRun = tc.dryRun
			calls := 0
			opts.ConsentFor = func(global bool) hookrun.Consent {
				calls++
				return hookrun.Consent{Global: global, Agents: tc.agents(calls)}
			}
			sum, err := Upload(context.Background(), opts)
			if err != nil {
				t.Fatal(err)
			}
			if sent := sum.SentSessions == 1; sent != tc.wantSent {
				t.Fatalf("sent = %v, want %v: %+v", sent, tc.wantSent, sum)
			}
			skips := sum.SkippedSessions[tc.wantSkip] + sum.SkippedSegments[tc.wantSkip]
			if tc.wantSkip != "" && (len(bodies) != 0 || skips != 1 || len(sum.Planned) != 0 && tc.wantSkip == SkipNotSelected) {
				t.Fatalf("posts = %d, summary %+v; want nothing sent and one %s", len(bodies), sum, tc.wantSkip)
			}
			if got := strings.Contains(strings.Join(bodies, ""), "REPLY_SECRET"); got != tc.wantSent {
				t.Errorf("reply sent = %v, want %v", got, tc.wantSent)
			}
		})
	}
}

func plansOf(specs ...[3]string) map[string]*routeSessionPlan {
	out := map[string]*routeSessionPlan{}
	base := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	for i, s := range specs {
		key := SessionKey("agentx", s[0])
		mod := base.Add(time.Duration(i) * time.Hour)
		if s[2] != "" {
			mod = base.Add(-time.Hour)
		}
		out[key] = &routeSessionPlan{key: key, file: agents.HistoryFile{SourceSystem: "agentx", SessionID: s[0], ParentSessionID: s[1], ModTime: mod}}
	}
	return out
}

func sessionIDs(plans []*routeSessionPlan) string {
	var ids []string
	for _, sp := range plans {
		ids = append(ids, sp.file.SessionID)
	}
	return strings.Join(ids, ",")
}

func TestPlansPutParentsBeforeTheirChildren(t *testing.T) {
	m := plansOf([3]string{"parent", "", ""}, [3]string{"child", "parent", "older"}, [3]string{"grandchild", "child", "older"}, [3]string{"loop-a", "loop-b", ""}, [3]string{"loop-b", "loop-a", ""})
	got := sessionIDs(sortedPlans(m))
	if strings.Index(got, "parent") > strings.Index(got, "child") || strings.Index(got, "child,") > strings.Index(got, "grandchild") {
		t.Errorf("order = %s", got)
	}
	if strings.Count(got, ",") != 4 {
		t.Errorf("order = %s, lost or repeated a session", got)
	}
	resume := sortedPlans(plansOf([3]string{"child", "parent", ""}, [3]string{"other", "", ""}))
	upload := sortedPlans(plansOf([3]string{"parent", "", ""}))
	r, u := deferChildrenOfUploads(resume, upload)
	if sessionIDs(r) != "other" || sessionIDs(u) != "parent,child" {
		t.Errorf("resume %s, upload %s", sessionIDs(r), sessionIDs(u))
	}
	chain := sortedPlans(plansOf([3]string{"child", "parent", ""}, [3]string{"grandchild", "child", "older"}))
	if r, u := deferChildrenOfUploads(chain, upload); len(r) != 0 || sessionIDs(u) != "parent,child,grandchild" {
		t.Errorf("chain: resume %s, upload %s", sessionIDs(r), sessionIDs(u))
	}
	w := &routeWork{b: &routeBucket{}, resume: resume, upload: upload, skipped: map[string]int{}}
	plan := buildUploadPlan([]*routeWork{w}, true)
	if plan.ResumeSessions != 2 || w.upload[0].overall != 2 || w.upload[1].overall != 3 || w.resume[0].overall != 1 {
		t.Errorf("plan resume %d, overall other %d parent %d child %d", plan.ResumeSessions, w.resume[0].overall, w.upload[0].overall, w.upload[1].overall)
	}
	if ids := referencedParentIDs([]string{"parent"}, resume, upload); !slices.Equal(ids, []string(nil)) {
		t.Errorf("referenced = %v, the listed parent again", ids)
	}
	if ids := referencedParentIDs(nil, resume); !slices.Equal(ids, []string{"parent"}) {
		t.Errorf("referenced = %v", ids)
	}
}

type parentProbeSource struct {
	consentingSource
	mu      sync.Mutex
	present map[string]bool
	onRead  func(sessionID string)
}

func (s *parentProbeSource) ReadHistory(ctx context.Context, file agents.HistoryFile, opts agents.HistoryReadOptions, emit func(agents.HistorySegment) error) error {
	if opts.IncludeSupplemental && s.onRead != nil {
		s.onRead(file.SessionID)
	}
	if opts.IncludeSupplemental && opts.ParentPresent != nil && file.ParentSessionID != "" {
		s.mu.Lock()
		s.present[file.SessionID] = opts.ParentPresent(file.ParentSessionID)
		s.mu.Unlock()
	}
	return s.consentingSource.ReadHistory(ctx, file, opts, emit)
}

func TestChildSeesItsParentUploadedFirstAndSkipsWithAHeldParent(t *testing.T) {
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	repoA := initTestGitRepo(t, "https://github.com/org-a/repo-a.git")
	st := singleTeamRoutingState(now, "acc1", "org-a", "team-a", "github.com/org-a/repo-a", true, true)
	old := now.Add(-5 * time.Hour)
	seg := func(id string) []agents.HistorySegment {
		s := supplementalSegment(repoA, old, supplementalRecord(semconv.TermaSessionStartEvent, old, nil))
		s.SessionID = id
		return []agents.HistorySegment{s}
	}
	src := &parentProbeSource{present: map[string]bool{}}
	src.source = "agentx"
	src.files = []agents.HistoryFile{
		{SourceSystem: "agentx", SessionID: "child", ParentSessionID: "parent", ModTime: old},
		{SourceSystem: "agentx", SessionID: "parent", ModTime: old.Add(time.Hour)},
		{SourceSystem: "agentx", SessionID: "orphan", ParentSessionID: "held-parent", ModTime: old},
	}
	src.segments = map[string][]agents.HistorySegment{"child": seg("child"), "parent": seg("parent"), "orphan": seg("orphan")}
	srv, _ := captureServer(t)
	for _, planFirst := range []bool{false, true} {
		var mu sync.Mutex
		asked := map[string][]string{}
		held := NewHeldSet()
		held.Add("agentx", "held-parent")
		opts := uploadOpts(t.TempDir(), st, srv, now, src)
		opts.ConsentFor = selectedAgents("agentx")
		opts.PlanFirst = planFirst
		opts.Holdings = stubHoldings{heldByTeam: map[string]HeldSet{"team-a": held}, mu: &mu, calls: &asked}
		src.present = map[string]bool{}
		sum, err := Upload(context.Background(), opts)
		if err != nil {
			t.Fatal(err)
		}
		if !src.present["child"] {
			t.Errorf("plan first %v: parent present = %v", planFirst, src.present)
		}
		if _, read := src.present["orphan"]; read || sum.SkippedSessions[SkipAlreadyHeld] != 1 {
			t.Errorf("plan first %v: a child of a held parent was read for upload (%v) or not counted held (%v)", planFirst, src.present, sum.SkippedSessions)
		}
		if !slices.Contains(asked["team-a"], "held-parent") {
			t.Errorf("plan first %v: holdings asked %v", planFirst, asked["team-a"])
		}
	}
}

func selectedAgents(names ...string) func(global bool) hookrun.Consent {
	return func(global bool) hookrun.Consent { return hookrun.Consent{Global: global, Agents: names} }
}

func TestAResumableSessionOutsideSinceStillCountsAsNotSelected(t *testing.T) {
	now := time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC)
	repoA := initTestGitRepo(t, "https://github.com/org-a/repo-a.git")
	ts := now.Add(-30 * 24 * time.Hour)
	src := &consentingSource{stubHistorySource{
		source:   "agentx",
		files:    []agents.HistoryFile{{SourceSystem: "agentx", SessionID: "s1", ModTime: ts, OutsideSince: true}},
		segments: map[string][]agents.HistorySegment{"s1": {supplementalSegment(repoA, ts, supplementalRecord(semconv.TermaSessionStartEvent, ts, nil))}},
	}}
	st := singleTeamRoutingState(now, "acc1", "org-a", "team-a", "github.com/org-a/repo-a", true, true)
	stateDir := t.TempDir()
	rs := NewRouteState("acc1", "default", "enr-team-a", "team-a")
	rs.MarkInProgress("agentx", "s1", now.Add(-time.Hour), 1, 10, ts)
	if err := SaveState(stateDir, rs); err != nil {
		t.Fatal(err)
	}
	srv, sent := captureServer(t)
	for _, planFirst := range []bool{false, true} {
		opts := uploadOpts(stateDir, st, srv, now, src)
		opts.PlanFirst, opts.Since, opts.ConsentFor = planFirst, now.Add(-time.Hour), selectedAgents()
		sum, err := Upload(context.Background(), opts)
		if err != nil {
			t.Fatal(err)
		}
		if sum.SkippedSegments[SkipNotSelected] != 1 || len(sent()) != 0 {
			t.Errorf("plan first %v: summary %+v, sent %v", planFirst, sum, sent())
		}
	}
}
