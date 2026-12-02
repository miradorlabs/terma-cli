package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	collogspb "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	coltracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
)

func checkOnlyClaimed(t contractReporter, e telemetryEvidence, sid, project string, keys ...string) {
	t.Helper()
	agent := func(res map[string]string) bool { return !termaService(res) }
	inferred := func(res map[string]string) bool {
		return res["terma.relay.attribution"] == "process" && res["terma.relay.session.id"] == sid
	}
	for _, r := range e.logs {
		if !agent(r.Resource) {
			continue
		}
		key := keys[0]
		for _, k := range keys {
			if r.Attrs[k] != "" {
				key = k
				break
			}
		}
		if r.Attrs[key] == "" && inferred(r.Resource) && r.Resource["mirador.project.id"] == project {
			continue
		}
		if r.Attrs[key] != sid || r.Resource["mirador.project.id"] != project {
			t.Errorf("relay forwarded a log that is not the claimed session's: %s %s=%q project=%q", r.Attrs["event.name"], key, r.Attrs[key], r.Resource["mirador.project.id"])
		}
	}
	for _, s := range e.spans {
		if agent(s.Resource) && s.Resource["mirador.project.id"] != project {
			t.Errorf("relay forwarded span %s without the claimed project", s.Name)
		}
		if a := s.Resource["terma.relay.attribution"]; a != "" && !inferred(s.Resource) {
			t.Errorf("span %s attributed by process to another session: %v", s.Name, s.Resource)
		}
		for _, k := range []string{"session.id", "conversation.id", "thread.id"} {
			if v := s.Attrs[k]; v != "" && v != sid && !(k == "thread.id" && isDigits(v)) {
				t.Errorf("relay forwarded span %s of another session: %s=%q", s.Name, k, v)
			}
		}
	}
	for _, m := range e.metrics {
		if m.Resource["mirador.project.id"] != project {
			t.Errorf("relay forwarded metric %s without the claimed project", m.Proto.GetName())
		}
		if a := m.Resource["terma.relay.attribution"]; a != "" && !inferred(m.Resource) {
			t.Errorf("metric %s attributed by process to another session: %v", m.Proto.GetName(), m.Resource)
		}
	}
}

func isDigits(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return s != ""
}

func fromTerma(r LogRecord) bool { return termaService(r.Resource) }

func termaService(res map[string]string) bool { return TermaService(res["service.name"]) }

func agentRecords(e telemetryEvidence) int {
	n := len(e.spans) + len(e.metrics)
	for _, r := range e.logs {
		if !fromTerma(r) {
			n++
		}
	}
	return n
}

func failUnclassified(t *testing.T, c map[string]int) {
	t.Helper()
	var keys []string
	for k := range c {
		if rest, ok := strings.CutPrefix(k, "unclassified."); ok {
			keys = append(keys, rest)
		}
	}
	if c["unclassified_overflow"] > 0 {
		keys = append(keys, "(and more: unclassified_overflow)")
	}
	if len(keys) == 0 {
		return
	}
	sort.Strings(keys)
	msg := fmt.Sprintf("withheld content met %d unclassified key(s) — classify each in internal/relay/allow.go as safe, or as content in content.go: %s", len(keys), strings.Join(keys, ", "))
	if os.Getenv("TERMA_E2E_UNCLASSIFIED") == "note" {
		t.Log(msg)
		h := harnessOf(t)
		for _, k := range keys {
			Note(UnclassifiedNotes, UnclassifiedNote(h, k))
		}
		return
	}
	t.Error(msg)
}

func noteRelayStats(t testing.TB, c map[string]int) {
	t.Helper()
	failBeforeLane(t, c)
	name := t.Name()
	totals := map[string]int{}
	for k, v := range c {
		family := k
		if i := strings.LastIndexByte(k, '.'); i > 0 && (strings.HasSuffix(k, ".logs") || strings.HasSuffix(k, ".traces") || strings.HasSuffix(k, ".metrics")) {
			family = k[:i]
		}
		totals[family] += v
	}
	keys := make([]string, 0, len(totals))
	for k := range totals {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s=%d", k, totals[k]))
	}
	Note(name, "relay: "+strings.Join(parts, " "))
}

func failBeforeLane(t testing.TB, c map[string]int) {
	t.Helper()
	if c == nil {
		t.Error("the relay's stats are unreadable, so its drops cannot be checked")
		return
	}
	if n := sum(c, "dropped.before_lane."); n != 0 {
		t.Errorf("the relay dropped %d records as made before this sign-in's telemetry began, in a run with no account switch: %v", n, c)
	}
}

func leakedFields(e telemetryEvidence) []string {
	return leakedFieldsOf(e, telemetryPrompt, "TERMA_TELEMETRY_REPLY", "TERMA_TELEMETRY_TOOL")
}

func leakedFieldsOf(e telemetryEvidence, markers ...string) []string {
	var out []string
	hit := func(where, k, v string) {
		for _, m := range markers {
			if strings.Contains(v, m) {
				out = append(out, where+"."+k)
				return
			}
		}
	}
	for _, s := range e.spans {
		for k, v := range s.Attrs {
			hit("span "+s.Name, k, v)
		}
		for _, ev := range s.Proto.GetEvents() {
			for k, v := range flatten(ev.GetAttributes()) {
				hit("span "+s.Name+" event "+ev.GetName(), k, v)
			}
		}
	}
	for _, r := range e.logs {
		for k, v := range r.Attrs {
			hit("log "+r.Attrs["event.name"], k, v)
		}
		hit("log "+r.Attrs["event.name"], "body", r.Body)
	}
	for _, s := range e.spans {
		for k, v := range s.Resource {
			hit("span resource", k, v)
		}
	}
	for _, r := range e.logs {
		for k, v := range r.Resource {
			hit("log resource", k, v)
		}
	}
	for _, m := range e.metrics {
		for k, v := range m.Resource {
			hit("metric resource", k, v)
		}
		for _, p := range m.Proto.GetSum().GetDataPoints() {
			for k, v := range flatten(p.GetAttributes()) {
				hit("metric "+m.Proto.GetName(), k, v)
			}
		}
	}
	return dedupe(out)
}

func dedupe(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, v := range in {
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}

func relayMode(content bool) string {
	return map[bool]string{true: "content", false: "withheld"}[content]
}

func TestRelayClaude(t *testing.T) {
	forEachClaude(t, func(t *testing.T, b Binary, newest bool) {
		ProvesAll(t, b, "relay.telemetry")
		for _, content := range []bool{true, false} {
			t.Run(relayMode(content), func(t *testing.T) {
				Proves(t, b.Harness, b.Version, map[bool]string{true: "relay.content_allowed", false: "relay.content_withheld"}[content])
				track(t)
				t.Setenv("ANTHROPIC_API_KEY", "synthetic-telemetry-key")
				sb := New(t, Isolated, WithClaude(b))
				sb.UseRelay(RelayOptions{Start: true, Content: content})
				checkClaudeRelayHelper(t, sb)
				var calls atomic.Int32
				provider := httptest.NewServer(claudeTelemetryProvider(&calls))
				defer provider.Close()
				sb.ClaudeBaseURL = provider.URL
				_, sid := sb.ClaudeHeadless(RouteAPIKey, telemetryPrompt, "--max-turns", "3", "--tools", "Bash", "--allowedTools", "Bash")
				awaitTelemetry(t, sb, func(r contractReporter, e telemetryEvidence) {
					checkClaudeTelemetry(r, e, sid, sb.ProjectID, !content)
					checkOnlyClaimed(r, e, sid, sb.ProjectID, "session.id")
					checkWorkingTree(r, e, "session.id", sid, sb.Repo, content)
				})
				if !content && t.Failed() {
					t.Logf("content upstream received: %v", leakedFields(sb.Receiver.evidence()))
				}
				checkTelemetrySchemaAt(t, sb.Receiver.evidence(), "claude", "relay/claude-"+relayMode(content), newest)
				sb.StopRelay()
				c := sb.RelayStats()
				noteRelayStats(t, c)
				failUnclassified(t, c)
				if n := sum(c, "dropped.unclaimed"); n > 0 {
					t.Errorf("an opted-in session lost %d records waiting for its claim: %v", n, c)
				}
			})
		}
	})
}

func checkClaudeRelayHelper(t *testing.T, sb *Sandbox) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(sb.ClaudeConfig, "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	var settings struct {
		Env               map[string]string `json:"env"`
		OtelHeadersHelper string            `json:"otelHeadersHelper"`
	}
	if err := json.Unmarshal(data, &settings); err != nil {
		t.Fatal(err)
	}
	_, inline := settings.Env["OTEL_EXPORTER_OTLP_HEADERS"]
	if runtime.GOOS == "windows" {
		if !inline || settings.OtelHeadersHelper != "" {
			t.Fatalf("Windows Claude is not on the inline relay header:\n%s", data)
		}
		return
	}
	if inline || !strings.HasSuffix(settings.OtelHeadersHelper, " relay auth-header --json || echo '{}'") {
		t.Fatalf("Claude does not authenticate to the relay through terma's helper:\n%s", data)
	}
}

func checkWorkingTree(t contractReporter, e telemetryEvidence, key, sid, repo string, content bool) {
	t.Helper()
	want := ""
	if content {
		want, _ = filepath.EvalSymlinks(repo)
	}
	checkout := map[string]string{
		"vcs.repository.url.full": "https://github.com/acme/repo", "vcs.owner.name": "acme", "vcs.repository.name": "repo",
		"vcs.provider.name": "github", "vcs.ref.head.name": "main", "vcs.ref.head.type": "branch",
		"terma.repository.worktree.linked": "false", "terma.repository.worktree.name": "",
	}
	n := 0
	for _, r := range e.logs {
		if termaService(r.Resource) || r.Attrs[key] != sid {
			continue
		}
		n++
		for _, stamp := range []string{"terma.repository.root", "terma.working_directory"} {
			if got := r.Resource[stamp]; got != want {
				t.Errorf("%s: %s = %q, want %q", r.Attrs["event.name"], stamp, got, want)
			}
		}
		for stamp, want := range checkout {
			if got := r.Resource[stamp]; got != want {
				t.Errorf("%s: %s = %q, want %q", r.Attrs["event.name"], stamp, got, want)
			}
		}
	}
	if n == 0 {
		t.Errorf("no record of session %s to check its working tree on", sid)
	}
}

func TestRelayCodex(t *testing.T) {
	forEachCodex(t, func(t *testing.T, b Binary, newest bool) {
		ProvesAll(t, b, "relay.telemetry")
		for _, content := range []bool{true, false} {
			t.Run(relayMode(content), func(t *testing.T) {
				Proves(t, b.Harness, b.Version, map[bool]string{true: "relay.content_allowed", false: "relay.content_withheld"}[content])
				track(t)
				t.Setenv("OPENAI_API_KEY", "synthetic-telemetry-key")
				sb := New(t, Isolated, WithCodex(b))
				sb.UseRelay(RelayOptions{Start: true, Content: content})
				var calls atomic.Int32
				provider := httptest.NewServer(codexTelemetryProvider(t, &calls))
				defer provider.Close()
				run := sb.CodexExec(RouteAPIKey, telemetryPrompt, fixtureCodexArgs(provider.URL)...)
				t.Cleanup(func() {
					if t.Failed() {
						t.Logf("Codex stdout:\n%s\nCodex stderr:\n%s", run.Stdout, run.Stderr)
					}
				})
				awaitTelemetry(t, sb, func(r contractReporter, e telemetryEvidence) {
					checkCodexTelemetry(r, e, run.ThreadID, sb.ProjectID, !content, true)
					checkOnlyClaimed(r, e, run.ThreadID, sb.ProjectID, "conversation.id", "thread_id")
				})
				if !content && t.Failed() {
					t.Logf("content upstream received: %v", leakedFields(sb.Receiver.evidence()))
				}
				checkTelemetrySchemaAt(t, sb.Receiver.evidence(), "codex", "relay/codex-"+relayMode(content), newest)
				sb.WaitRelayCount("attributed_by_process.metrics", 1, 30*time.Second)
				sb.StopRelay()
				c := sb.RelayStats()
				noteRelayStats(t, c)
				failUnclassified(t, c)
				if n := sum(c, "dropped.unclaimed"); n > 0 {
					t.Errorf("an opted-in session lost %d records waiting for its claim: %v", n, c)
				}
				if sum(c, "attributed_by_process.metrics") == 0 {
					t.Errorf("no Codex metric was attributed by its process: %v", c)
				}
				if n := sum(c, "dropped.") - sum(c, "dropped.no_session_trace"); n > 0 {
					Note(t.Name(), fmt.Sprintf("dropped %d records other than unnamed traces", n))
				}
			})
		}
	})
}

func TestRelayNegativeControls(t *testing.T) {
	forEachClaude(t, func(t *testing.T, b Binary, _ bool) {
		ProvesAll(t, b, "relay.only_opted_in")
		const hold = 3 * time.Second
		run := func(t *testing.T, sb *Sandbox) string {
			var calls atomic.Int32
			provider := httptest.NewServer(claudeTelemetryProvider(&calls))
			defer provider.Close()
			sb.ClaudeBaseURL = provider.URL
			_, sid := sb.ClaudeHeadless(RouteAPIKey, telemetryPrompt, "--max-turns", "3", "--tools", "Bash", "--allowedTools", "Bash")
			return sid
		}
		expectNothing := func(t *testing.T, sb *Sandbox, reason string) {
			time.Sleep(hold + 3*time.Second)
			if n := agentRecords(sb.Receiver.evidence()); n != 0 {
				t.Errorf("%d agent records reached upstream for a session nobody opted in", n)
			}
			sb.StopRelay()
			c := sb.RelayStats()
			noteRelayStats(t, c)
			failUnclassified(t, c)
			if sum(c, "received.") == 0 {
				t.Fatalf("the relay received nothing, so the control proves nothing: %v", c)
			}
			if sum(c, "forwarded.") != 0 || sum(c, "dropped."+reason) == 0 {
				t.Errorf("want everything dropped as %s: %v", reason, c)
			}
		}
		for _, where := range []string{"outside-repo", "unlisted-repo"} {
			t.Run(where, func(t *testing.T) {
				track(t)
				t.Setenv("ANTHROPIC_API_KEY", "synthetic-telemetry-key")
				sb := New(t, Isolated, WithClaude(b))
				sb.UseRelay(RelayOptions{Start: true, Hold: hold})
				dir := filepath.Join(sb.Dir, where)
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				if where == "unlisted-repo" {
					sb.gitIn(dir, "init", "-q", "-b", "main")
				}
				sb.WorkDir = dir
				run(t, sb)
				expectNothing(t, sb, "unknown_location")
				if c := sb.RelayStats(); sum(c, "dropped.unclaimed_expired") != 0 {
					t.Errorf("a marked session's records were held to expiry: %v", c)
				}
			})
		}
		t.Run("hooks-off", func(t *testing.T) {
			track(t)
			t.Setenv("ANTHROPIC_API_KEY", "synthetic-telemetry-key")
			sb := New(t, Isolated, WithClaude(b))
			sb.ExtraEnv = append(sb.ExtraEnv, "TERMA_HOOKS=0")
			sb.UseRelay(RelayOptions{Start: true, Hold: hold})
			run(t, sb)
			expectNothing(t, sb, "unclaimed_expired")
		})
		t.Run("no-key", func(t *testing.T) {
			track(t)
			t.Setenv("ANTHROPIC_API_KEY", "synthetic-telemetry-key")
			sb := New(t, Isolated, WithClaude(b))
			sb.UseRelay(RelayOptions{Start: true, Hold: hold, ServerKey: true, NoKey: true})
			run(t, sb)
			expectNothing(t, sb, "no_key")
		})
	})
}

func TestRelayColdStart(t *testing.T) {
	forEachClaude(t, func(t *testing.T, b Binary, _ bool) {
		ProvesAll(t, b, "relay.cold_start")
		track(t)
		t.Setenv("ANTHROPIC_API_KEY", "synthetic-telemetry-key")
		sb := New(t, Isolated, WithClaude(b))
		sb.UseRelay(RelayOptions{})
		var calls atomic.Int32
		provider := httptest.NewServer(claudeTelemetryProvider(&calls))
		defer provider.Close()
		sb.ClaudeBaseURL = provider.URL
		_, sid := sb.ClaudeHeadless(RouteAPIKey, telemetryPrompt, "--max-turns", "3", "--tools", "Bash", "--allowedTools", "Bash")
		if !sb.waitRelay(10 * time.Second) {
			t.Fatal("no hook started the relay")
		}
		sb.logHookRelayOnFailure()
		awaitTelemetry(t, sb, func(r contractReporter, e telemetryEvidence) {
			checkClaudeTelemetry(r, e, sid, sb.ProjectID, true)
		})
		sb.StopRelay()
		c := sb.RelayStats()
		noteRelayStats(t, c)
		failUnclassified(t, c)
	})
}

func TestRelayLateClaim(t *testing.T) {
	forEachClaude(t, func(t *testing.T, b Binary, _ bool) {
		ProvesAll(t, b, "relay.late_claim")
		track(t)
		t.Setenv("ANTHROPIC_API_KEY", "synthetic-telemetry-key")
		sb := New(t, Isolated, WithClaude(b))
		sb.ExtraEnv = append(sb.ExtraEnv, "TERMA_HOOKS=0")
		sb.UseRelay(RelayOptions{Start: true, Hold: time.Minute})
		dir := filepath.Join(sb.Dir, "elsewhere")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		sb.WorkDir = dir
		var calls atomic.Int32
		provider := httptest.NewServer(claudeTelemetryProvider(&calls))
		defer provider.Close()
		sb.ClaudeBaseURL = provider.URL
		_, sid := sb.ClaudeHeadless(RouteAPIKey, telemetryPrompt, "--max-turns", "3", "--tools", "Bash", "--allowedTools", "Bash")
		time.Sleep(3 * time.Second)
		if n := agentRecords(sb.Receiver.evidence()); n != 0 {
			t.Fatalf("%d records reached upstream before any claim", n)
		}
		claim := fmt.Sprintf(`{"project_id":%q,"tool":"claude-code","account":%q,"repository":{"origin":"github.com/acme/repo"},"claimed_at":%q}`, sb.ProjectID, sb.profileLane("default"), time.Now().UTC().Format(time.RFC3339Nano))
		sb.writeAbs(filepath.Join(sb.TermaConfig, "relay", "claims", sid+".json"), claim+"\n")
		deadline := time.Now().Add(30 * time.Second)
		for agentRecords(sb.Receiver.evidence()) == 0 && time.Now().Before(deadline) {
			time.Sleep(500 * time.Millisecond)
		}
		var failures contractFailures
		checkOnlyClaimed(&failures, sb.Receiver.evidence(), sid, sb.ProjectID, "session.id")
		for _, f := range failures {
			t.Error(f)
		}
		sb.StopRelay()
		c := sb.RelayStats()
		noteRelayStats(t, c)
		failUnclassified(t, c)
		if c["released_after_hold"] == 0 || sum(c, "forwarded.") == 0 || sum(c, "dropped.unclaimed") != 0 {
			t.Errorf("want everything held and then released by the late claim: %v", c)
		}
	})
}

func reached(r *Receiver) map[string]map[string]bool {
	out := map[string]map[string]bool{}
	note := func(session, what string) {
		if session == "" {
			return
		}
		if out[session] == nil {
			out[session] = map[string]bool{}
		}
		out[session][what] = true
	}
	for _, req := range r.Requests() {
		switch m := req.Payload.(type) {
		case *collogspb.ExportLogsServiceRequest:
			for _, rl := range m.ResourceLogs {
				res := flatten(rl.GetResource().GetAttributes())
				if termaService(res) {
					continue
				}
				for _, sl := range rl.ScopeLogs {
					for _, lr := range sl.LogRecords {
						a := flatten(lr.Attributes)
						s := a["session.id"] + a["conversation.id"]
						note(s, "key "+req.Authorization)
						note(s, "team "+req.Project)
						note(s, "project "+res["mirador.project.id"])
					}
				}
			}
		case *coltracepb.ExportTraceServiceRequest:
			for _, rs := range m.ResourceSpans {
				res := flatten(rs.GetResource().GetAttributes())
				for _, ss := range rs.ScopeSpans {
					for _, sp := range ss.Spans {
						a := flatten(sp.Attributes)
						note(a["session.id"], "key "+req.Authorization)
						note(a["session.id"], "team "+req.Project)
						note(a["session.id"], "project "+res["mirador.project.id"])
					}
				}
			}
		}
	}
	return out
}

func (sb *Sandbox) checkSentAsPerson(t *testing.T, team string) {
	t.Helper()
	reqs := sb.Receiver.Requests()
	if len(reqs) == 0 {
		t.Error("nothing reached the ingest")
	}
	for _, r := range reqs {
		if r.Authorization != personBearer() || r.Project != team {
			t.Errorf("%s reached the ingest with %q naming team %q, want the person's sign-in naming %s", r.Path, r.Authorization, r.Project, team)
		}
	}
}

func asPerson(team string) map[string]bool {
	return map[string]bool{"key " + personBearer(): true, "team " + team: true, "project " + team: true}
}

func TestRelayConcurrentProjects(t *testing.T) {
	forEachClaude(t, func(t *testing.T, b Binary, _ bool) {
		ProvesAll(t, b, "relay.concurrent_projects")
		track(t)
		t.Setenv("ANTHROPIC_API_KEY", "synthetic-telemetry-key")
		sb := New(t, Isolated, WithClaude(b), WithRepositories("github.com/acme/repo", "github.com/acme/other"))
		const otherProject = "proj_other"
		other := filepath.Join(sb.Dir, "other")
		personal := filepath.Join(sb.Dir, "personal")
		for _, d := range []string{other, personal} {
			if err := os.MkdirAll(d, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"config", "user.email", "live@terma.test"}, {"config", "user.name", "Terma Live"}, {"remote", "add", "origin", "git@github.com:acme/other.git"}, {"commit", "-q", "--allow-empty", "-m", "init"}} {
			sb.gitIn(other, args...)
		}
		sb.SignIn("other")
		otherEnv := []string{"TERMA_PROFILE=other"}
		sb.Setup(otherEnv, "--project", otherProject, "--harness", setupHarnesses)
		sb.UseRelay(RelayOptions{Start: true, Hold: 5 * time.Second})

		var calls atomic.Int32
		provider := httptest.NewServer(claudeTelemetryProvider(&calls))
		defer provider.Close()
		sb.ClaudeBaseURL = provider.URL
		sids := map[string]string{}
		var mu sync.Mutex
		var wg sync.WaitGroup
		for name, dir := range map[string]string{"live": sb.Repo, "other": other, "personal": personal} {
			wg.Go(func() {
				var env []string
				if name == "other" {
					env = otherEnv
				}
				_, sid := sb.ClaudeHeadlessEnv(dir, env, RouteAPIKey, telemetryPrompt, "--max-turns", "3", "--tools", "Bash", "--allowedTools", "Bash")
				mu.Lock()
				sids[name] = sid
				mu.Unlock()
			})
		}
		wg.Wait()
		want := map[string]map[string]bool{
			sids["live"]:  asPerson(sb.ProjectID),
			sids["other"]: asPerson(otherProject),
		}
		deadline := time.Now().Add(45 * time.Second)
		var got map[string]map[string]bool
		for {
			got = reached(sb.Receiver)
			if len(got[sids["live"]]) > 0 && len(got[sids["other"]]) > 0 || time.Now().After(deadline) {
				break
			}
			time.Sleep(time.Second)
		}
		time.Sleep(7 * time.Second)
		got = reached(sb.Receiver)
		for sid, facts := range want {
			if fmt.Sprint(got[sid]) != fmt.Sprint(facts) {
				t.Errorf("session %s reached upstream as %v, want %v", sid, got[sid], facts)
			}
		}
		if leaked := got[sids["personal"]]; len(leaked) > 0 {
			t.Errorf("the personal session reached upstream: %v", leaked)
		}
		sb.StopRelay()
		c := sb.RelayStats()
		noteRelayStats(t, c)
		failUnclassified(t, c)
	})
}

func TestRelayCodexColdStart(t *testing.T) {
	forEachCodex(t, func(t *testing.T, b Binary, _ bool) {
		ProvesAll(t, b, "relay.cold_start")
		track(t)
		t.Setenv("OPENAI_API_KEY", "synthetic-telemetry-key")
		sb := New(t, Isolated, WithCodex(b))
		sb.UseRelay(RelayOptions{})
		var calls atomic.Int32
		provider := httptest.NewServer(codexTelemetryProvider(t, &calls))
		defer provider.Close()
		run := sb.CodexExec(RouteAPIKey, telemetryPrompt, fixtureCodexArgs(provider.URL)...)
		if !sb.waitRelay(10 * time.Second) {
			t.Fatal("no Codex hook started the relay")
		}
		sb.logHookRelayOnFailure()
		awaitTelemetry(t, sb, func(r contractReporter, e telemetryEvidence) {
			checkCodexTelemetry(r, e, run.ThreadID, sb.ProjectID, true, true)
		})
		sb.StopRelay()
		c := sb.RelayStats()
		noteRelayStats(t, c)
		failUnclassified(t, c)
	})
}

const fileSecret = "TERMA_FILE_SECRET_CONTENT"

func claudeScriptedProvider(calls *atomic.Int32, steps []map[string]any) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/v1/messages") {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{}`)
			return
		}
		call := int(calls.Add(1))
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("request-id", fmt.Sprintf("req_scripted_%d", call))
		emit := func(name string, payload any) {
			data, _ := json.Marshal(payload)
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, data)
		}
		emit("message_start", map[string]any{"type": "message_start", "message": map[string]any{"id": fmt.Sprintf("msg_scripted_%d", call), "type": "message", "role": "assistant", "model": "claude-haiku-4-5", "content": []any{}, "stop_reason": nil, "stop_sequence": nil, "usage": map[string]any{"input_tokens": 12, "output_tokens": 0}}})
		stop := "end_turn"
		if call <= len(steps) {
			stop = "tool_use"
			step := steps[call-1]
			emit("content_block_start", map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "tool_use", "id": fmt.Sprintf("toolu_scripted_%d", call), "name": step["name"], "input": map[string]any{}}})
			input, _ := json.Marshal(step["input"])
			emit("content_block_delta", map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "input_json_delta", "partial_json": string(input)}})
		} else {
			emit("content_block_start", map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "text", "text": ""}})
			emit("content_block_delta", map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "text_delta", "text": "TERMA_TELEMETRY_REPLY"}})
		}
		emit("content_block_stop", map[string]any{"type": "content_block_stop", "index": 0})
		emit("message_delta", map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": stop, "stop_sequence": nil}, "usage": map[string]any{"output_tokens": 4}})
		emit("message_stop", map[string]any{"type": "message_stop"})
	})
}

func TestRelayClaudeFileToolsContent(t *testing.T) {
	forEachClaude(t, func(t *testing.T, b Binary, _ bool) {
		for _, content := range []bool{false, true} {
			t.Run(relayMode(content), func(t *testing.T) {
				Proves(t, b.Harness, b.Version, map[bool]string{true: "relay.content_allowed", false: "relay.content_withheld"}[content])
				track(t)
				t.Setenv("ANTHROPIC_API_KEY", "synthetic-telemetry-key")
				sb := New(t, Isolated, WithClaude(b))
				sb.UseRelay(RelayOptions{Start: true, Content: content})
				path := filepath.Join(sb.Repo, "secret.txt")
				steps := []map[string]any{
					{"name": "Write", "input": map[string]any{"file_path": path, "content": fileSecret + " line one\n"}},
					{"name": "Read", "input": map[string]any{"file_path": path}},
					{"name": "Edit", "input": map[string]any{"file_path": path, "old_string": "line one", "new_string": fileSecret + " edited"}},
				}
				var calls atomic.Int32
				provider := httptest.NewServer(claudeScriptedProvider(&calls, steps))
				defer provider.Close()
				sb.ClaudeBaseURL = provider.URL
				_, sid := sb.ClaudeHeadless(RouteAPIKey, "Write, read and edit the file.", "--max-turns", "6", "--tools", "Write,Read,Edit", "--allowedTools", "Write,Read,Edit", "--permission-mode", "acceptEdits")
				if calls.Load() < int32(len(steps))+1 {
					t.Fatalf("provider calls = %d: Claude did not run the scripted tools", calls.Load())
				}
				deadline := time.Now().Add(30 * time.Second)
				for len(sb.APIRequests(sid, time.Second)) < len(steps)+1 && time.Now().Before(deadline) {
					time.Sleep(time.Second)
				}
				time.Sleep(3 * time.Second)
				e := sb.Receiver.evidence()
				var found []string
				for _, f := range leakedFieldsOf(e, fileSecret) {
					found = append(found, f)
				}
				if content && len(found) == 0 {
					t.Errorf("tool content allowed, but the file's contents reached upstream nowhere")
				}
				if !content && len(found) > 0 {
					t.Errorf("tool content withheld, but the file's contents reached upstream in: %v", found)
				}
				var failures contractFailures
				checkOnlyClaimed(&failures, e, sid, sb.ProjectID, "session.id")
				for _, f := range failures {
					t.Error(f)
				}
				sb.StopRelay()
				c := sb.RelayStats()
				noteRelayStats(t, c)
				failUnclassified(t, c)
				if content {
					Note(t.Name(), "file contents upstream in: "+strings.Join(found, ", "))
				}
			})
		}
	})
}

func (sb *Sandbox) resumeClaude(dir, sid, prompt string) (string, error) {
	args := []string{"-p", prompt, "--output-format", "json", "--max-turns", "3", "--tools", "Bash", "--allowedTools", "Bash",
		"--model", "claude-haiku-4-5", "--strict-mcp-config", "--no-chrome", "--disable-slash-commands", "--resume", sid}
	ctx, cancel := context.WithTimeout(context.Background(), scenarioTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, sb.claudeLauncher(), args...)
	cmd.Dir = dir
	cmd.Env = sb.claudeEnv(RouteAPIKey)
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("%v: %s", err, out)
	}
	var result struct {
		SessionID string `json:"session_id"`
	}
	_ = json.Unmarshal(out, &result)
	return result.SessionID, nil
}

func TestRelayResumedElsewhere(t *testing.T) {
	forEachClaude(t, func(t *testing.T, b Binary, _ bool) {
		ProvesAll(t, b, "relay.resumed_elsewhere")
		track(t)
		t.Setenv("ANTHROPIC_API_KEY", "synthetic-telemetry-key")
		sb := New(t, Isolated, WithClaude(b))
		sb.UseRelay(RelayOptions{Start: true, Hold: 3 * time.Second})
		var calls atomic.Int32
		provider := httptest.NewServer(claudeTelemetryProvider(&calls))
		defer provider.Close()
		sb.ClaudeBaseURL = provider.URL
		_, sid := sb.ClaudeHeadless(RouteAPIKey, telemetryPrompt, "--max-turns", "3", "--tools", "Bash", "--allowedTools", "Bash")
		personal := filepath.Join(sb.Dir, "personal")
		if err := os.MkdirAll(personal, 0o700); err != nil {
			t.Fatal(err)
		}
		const personalPrompt = "TERMA_PERSONAL_WORK please"
		resumed, err := sb.resumeClaude(personal, sid, personalPrompt)
		if err != nil {
			Note(t.Name(), "resume elsewhere: Claude refused ("+strings.SplitN(err.Error(), "\n", 2)[0]+")")
			return
		}
		time.Sleep(8 * time.Second)
		leaked := leakedFieldsOf(sb.Receiver.evidence(), "TERMA_PERSONAL_WORK")
		records := 0
		for _, r := range sb.Receiver.evidence().logs {
			if r.Attrs["event.name"] == "user_prompt" && r.Attrs["session.id"] == resumed && r.Attrs["prompt_length"] == fmt.Sprint(len(personalPrompt)) {
				records++
			}
		}
		sb.StopRelay()
		c := sb.RelayStats()
		noteRelayStats(t, c)
		failUnclassified(t, c)
		switch {
		case resumed != sid:
			Note(t.Name(), "resume elsewhere: Claude gave the resumed run a new session id, so the claim does not follow it")
		case records > 0 || len(leaked) > 0:
			t.Errorf("a session claimed in the repository and resumed in a personal directory was forwarded: prompt records %d, content in %v", records, leaked)
		default:
			Note(t.Name(), "resume elsewhere: same session id, nothing forwarded")
		}
	})
}
