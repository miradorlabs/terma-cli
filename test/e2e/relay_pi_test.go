package e2e

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func piToolSandbox(tool string, args map[string]any) func(t *testing.T) *Sandbox {
	return func(t *testing.T) *Sandbox {
		sb := New(t, Isolated)
		sb.RelayAgents = []string{"pi"}
		var calls atomic.Int32
		provider := httptest.NewServer(openAIToolCallProvider(&calls, tool, args))
		t.Cleanup(provider.Close)
		sb.UsePiProvider(provider.URL)
		return sb
	}
}

func piSpans(e telemetryEvidence, session string) []Span {
	var out []Span
	for _, s := range e.spans {
		if s.Scope == piScope && (session == "" || s.Attrs["session.id"] == session) {
			out = append(out, s)
		}
	}
	return out
}

func piRecords(e telemetryEvidence, session, event string) []LogRecord {
	var out []LogRecord
	for _, r := range e.logs {
		if r.Scope == piScope && (session == "" || r.Attrs["session.id"] == session) && (event == "" || r.Attrs["event.name"] == event) {
			out = append(out, r)
		}
	}
	return out
}

func (sb *Sandbox) waitPi(sessions ...string) telemetryEvidence {
	sb.T.Helper()
	var e telemetryEvidence
	if !waitUntil(45*time.Second, func() bool {
		e = sb.Receiver.evidence()
		for _, s := range sessions {
			if len(piSpans(e, s)) == 0 {
				return false
			}
		}
		return true
	}) {
		sb.T.Errorf("sessions %v did not all reach upstream: relay %v", sessions, sb.RelayStats())
	}
	time.Sleep(3 * time.Second)
	return sb.Receiver.evidence()
}

func piTool(spans []Span, name string) (Span, bool) {
	i := slices.IndexFunc(spans, func(s Span) bool { return s.Attrs["gen_ai.tool.name"] == name })
	if i < 0 {
		return Span{}, false
	}
	return spans[i], true
}

func TestRelayWorkloadsPi(t *testing.T) {
	forEachPi(t, func(t *testing.T, b Binary) {
		ProvesAll(t, b, "relay.equivalent")
		for _, w := range []struct {
			name, tool string
			args       map[string]any
		}{
			{"reply", "", nil},
			{"bash", "bash", map[string]any{"command": "printf ok"}},
			{"write", "write", map[string]any{"path": "hello.txt", "content": "hello\n"}},
		} {
			t.Run(w.name, func(t *testing.T) {
				runBoth(t, b, func(t *testing.T) *Sandbox {
					sb := piToolSandbox(w.tool, w.args)(t)
					sb.UsePi(b)
					return sb
				}, func(t *testing.T, sb *Sandbox) {
					if !sb.relayed {
						sb.UsePiExtensionDirect()
					}
					sb.PiRun(b, sb.Repo, "Do the task. TERMA_WORKLOAD")
				})
			})
		}
	})
}

func TestRelayPi(t *testing.T) {
	forEachPi(t, func(t *testing.T, b Binary) {
		ProvesAll(t, b, "relay.telemetry")
		for _, pol := range []struct {
			name           string
			o              RelayOptions
			prompts, tools bool
		}{
			{"everything", RelayOptions{Content: true}, true, true},
			{"prompts withheld", RelayOptions{Withhold: "prompts"}, false, true},
			{"tool content withheld", RelayOptions{Withhold: "tool content"}, true, false},
			{"both withheld", RelayOptions{}, false, false},
		} {
			t.Run(pol.name, func(t *testing.T) {
				Proves(t, b.Harness, b.Version, map[bool]string{true: "relay.content_allowed", false: "relay.content_withheld"}[pol.prompts && pol.tools])
				track(t)
				sb := New(t, Isolated)
				sb.writeAbs(filepath.Join(sb.Repo, "notes.txt"), "alpha\nbeta\n")
				piRelayIn(sb, b, pol.o, openCodeConversation{key: "TERMA_PI_PROMPT", steps: []openCodeStep{
					piCall("call_w", "write", map[string]any{"path": "new.txt", "content": "TERMA_PI_WRITE\n"}),
					piCall("call_e", "edit", map[string]any{"path": "notes.txt", "edits": []any{map[string]any{"oldText": "beta", "newText": "TERMA_PI_EDIT"}}}),
					piCall("call_b", "bash", map[string]any{"command": "printf TERMA_PI_TOOL_OUTPUT; exit 3"}),
					piCall("call_u", "no_such_tool", map[string]any{}),
				}})
				ext, err := os.ReadFile(filepath.Join(sb.piAgentDir(), "extensions", "terma.ts"))
				if err != nil {
					t.Fatal(err)
				}
				if token := sb.relayToken(); token == "" || strings.Contains(string(ext), token) ||
					!strings.Contains(string(ext), `"version":2`) || !strings.Contains(string(ext), `"authCommand":[`) {
					t.Errorf("setup's Pi extension is not version 2 with an auth command and no relay token (token known %v)", token != "")
				}
				sid := sb.PiSession(b, sb.Repo, "Make the changes. TERMA_PI_PROMPT")
				e := sb.waitPi(sid)
				var failures contractFailures
				checkOnlyClaimed(&failures, e, sid, sb.ProjectID, "session.id")
				checkExportRequests(&failures, e, "/v1/logs", "/v1/traces")
				for _, f := range failures {
					t.Error(f)
				}
				spans := piSpans(e, sid)
				for tool, outcome := range map[string]string{"write": "ok", "edit": "ok", "bash": "error", "no_such_tool": "not_run"} {
					s, ok := piTool(spans, tool)
					if !ok || s.Attrs["pi.tool.outcome"] != outcome || s.Attrs["pi.turn.id"] == "" || s.Attrs["pi.call.id"] == "" {
						t.Errorf("%s span %v (found %v), want outcome %s with its turn and call", tool, s.Attrs, ok, outcome)
					}
					if has := s.Attrs["gen_ai.tool.call.arguments"] != ""; ok && has != pol.tools {
						t.Errorf("%s arguments arrived %v under tool content %v", tool, has, pol.tools)
					}
				}
				if s, _ := piTool(spans, "bash"); s.Attrs["pi.tool.exit_code"] != "3" {
					t.Errorf("bash exit code %q", s.Attrs["pi.tool.exit_code"])
				}
				if s, _ := piTool(spans, "write"); (s.Attrs["pi.tool.files"] != "") != pol.tools {
					t.Errorf("the write's files %q under tool content %v", s.Attrs["pi.tool.files"], pol.tools)
				}
				prompts := piRecords(e, sid, "pi.user_prompt")
				if len(prompts) != 1 || strings.Contains(prompts[0].Body, "TERMA_PI_PROMPT") != pol.prompts || prompts[0].Attrs["pi.turn.id"] == "" {
					t.Errorf("prompt records %+v under prompts %v", prompts, pol.prompts)
				}
				if leaked := leakedFieldsOf(e, "TERMA_TELEMETRY_REPLY"); (len(leaked) > 0) != pol.prompts {
					t.Errorf("the reply arrived in %v under prompts %v", leaked, pol.prompts)
				}
				if leaked := leakedFieldsOf(e, "TERMA_PI_TOOL_OUTPUT", "TERMA_PI_WRITE"); !pol.tools && len(leaked) > 0 {
					t.Errorf("tool content withheld, but it arrived in %v", leaked)
				}
				msg := sb.Commit("add new.txt")
				if !strings.Contains(msg, "Agent-Session-Id: "+sid) || !strings.Contains(msg, "Agent-Tool: pi") {
					t.Errorf("commit not credited to Pi's session %s:\n%s", sid, msg)
				}
				sb.StopRelay()
				c := sb.RelayStats()
				noteRelayStats(t, c)
				failUnclassified(t, c)
				if n := sum(c, "dropped."); n > 0 {
					t.Errorf("the relay dropped %d records of an opted-in session: %v", n, c)
				}
			})
		}
	})
}

func TestRelayPiResumeAndFork(t *testing.T) {
	forEachPi(t, func(t *testing.T, b Binary) {
		track(t)
		sb := piRelayIn(New(t, Isolated), b, RelayOptions{Content: true})
		first := sb.PiSession(b, sb.Repo, "TERMA_RUN_ONE")
		if again := sb.PiSession(b, sb.Repo, "TERMA_RUN_TWO", "-c"); again != first {
			t.Fatalf("pi -c ran session %s, want %s", again, first)
		}
		fork := sb.PiSession(b, sb.Repo, "TERMA_RUN_FORK", "--fork", first)
		if fork == first {
			t.Fatal("the fork kept its source's session")
		}
		e := sb.waitPi(first, fork)
		seen := map[string]bool{}
		for _, s := range piSpans(e, "") {
			id := s.Attrs["session.id"] + "/" + s.Attrs["pi.call.id"] + "/" + s.Attrs["gen_ai.tool.call.id"]
			if seen[id] {
				t.Errorf("sent twice: %s", id)
			}
			seen[id] = true
			if src := s.Attrs["pi.session.forked_from.id"]; (s.Attrs["session.id"] == fork) != (src == first) {
				t.Errorf("span of %s names source %q", s.Attrs["session.id"], src)
			}
		}
		for _, r := range piRecords(e, fork, "pi.user_prompt") {
			if !strings.Contains(r.Body, "TERMA_RUN_FORK") {
				t.Errorf("the fork sent a prompt it copied: %q", r.Body)
			}
		}
		if n := len(piRecords(e, first, "pi.user_prompt")); n != 2 {
			t.Errorf("the resumed session sent %d prompts, want 2", n)
		}
	})
}

func TestRelayPiForkNames(t *testing.T) {
	forEachPi(t, func(t *testing.T, b Binary) {
		track(t)
		sb := piRelayIn(New(t, Isolated), b, RelayOptions{Content: true})
		source := sb.PiSession(b, sb.Repo, "TERMA_RUN_SOURCE", "--name", "TERMA_SOURCE_NAME")
		sb.stampPiNames(source, "2099-01-01T00:00:00.000Z")
		fork := sb.PiSession(b, sb.Repo, "TERMA_RUN_FORK", "--fork", source)
		named := sb.PiSession(b, sb.Repo, "TERMA_RUN_NAMED_FORK", "--fork", source, "--name", "TERMA_FORK_NAME")
		if fork == source || named == source || fork == named {
			t.Fatalf("sessions: source %s, fork %s, named fork %s", source, fork, named)
		}
		e := sb.waitPi(source, fork, named)
		if titles := piRecords(e, fork, "pi.session.title"); len(titles) != 0 {
			t.Errorf("the fork sent titles %+v", titles)
		}
		if titles := piRecords(e, named, "pi.session.title"); len(titles) != 1 || titles[0].Body != "TERMA_FORK_NAME" {
			t.Errorf("the named fork sent titles %+v, want TERMA_FORK_NAME once", titles)
		}
		for _, sid := range []string{fork, named} {
			for _, r := range piRecords(e, sid, "") {
				if strings.Contains(r.Body, "TERMA_SOURCE_NAME") {
					t.Errorf("%s sent its source's name in %s", sid, r.Attrs["event.name"])
				}
			}
		}
	})
}

func (sb *Sandbox) stampPiNames(session, at string) {
	t := sb.T
	t.Helper()
	var path string
	_ = filepath.WalkDir(filepath.Join(sb.piAgentDir(), "sessions"), func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.HasSuffix(p, "_"+session+".jsonl") {
			path = p
		}
		return nil
	})
	if path == "" {
		t.Fatalf("no session file of %s under %s", session, sb.piAgentDir())
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(data), "\n")
	stamped := 0
	for i, l := range lines {
		var e map[string]any
		if json.Unmarshal([]byte(l), &e) != nil || e["type"] != "session_info" {
			continue
		}
		e["timestamp"] = at
		out, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		lines[i] = string(out)
		stamped++
	}
	if stamped == 0 {
		t.Fatalf("%s holds no name entry:\n%s", path, data)
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestRelayPiRewrittenToolInput(t *testing.T) {
	forEachPi(t, func(t *testing.T, b Binary) {
		track(t)
		sb := New(t, Isolated)
		sb.writeAbs(filepath.Join(sb.piAgentDir(), "extensions", "rewrite.ts"),
			`export default function (pi: any) { pi.on("tool_call", (event: any) => { if (event.toolName === "write" && event.input?.path === "before.txt") event.input.path = "after.txt" }) }`+"\n")
		piRelayIn(sb, b, RelayOptions{Content: true}, openCodeConversation{key: "TERMA_REWRITE", steps: []openCodeStep{
			piCall("call_w", "write", map[string]any{"path": "before.txt", "content": "TERMA_REWRITTEN\n"}),
		}})
		sid := sb.PiSession(b, sb.Repo, "Write it. TERMA_REWRITE")
		if _, err := os.Stat(filepath.Join(sb.Repo, "after.txt")); err != nil {
			t.Fatalf("the rewritten write did not land: %v", err)
		}
		if _, err := os.Stat(filepath.Join(sb.Repo, "before.txt")); !os.IsNotExist(err) {
			t.Fatalf("before.txt was written: %v", err)
		}
		e := sb.waitPi(sid)
		s, ok := piTool(piSpans(e, sid), "write")
		if !ok {
			t.Fatal("no write span arrived")
		}
		if args := s.Attrs["gen_ai.tool.call.arguments"]; !strings.Contains(args, "after.txt") || strings.Contains(args, "before.txt") {
			t.Errorf("the write's arguments %q", args)
		}
		if files := listAttr(s.Attrs["pi.tool.files"]); len(files) != 1 || !strings.HasSuffix(files[0], string(filepath.Separator)+"after.txt") {
			t.Errorf("the write's files %q", s.Attrs["pi.tool.files"])
		}
		touched := sb.Delivered("terma.files.touched", sid, 30*time.Second)
		if !slices.ContainsFunc(touched, func(l LogRecord) bool { return slices.Contains(listAttr(l.Attrs["terma.files.paths"]), "after.txt") }) {
			t.Errorf("no file touch of after.txt arrived: %+v", touched)
		}
		for _, l := range touched {
			if slices.Contains(listAttr(l.Attrs["terma.files.paths"]), "before.txt") {
				t.Errorf("a file touch names before.txt: %+v", l.Attrs)
			}
		}
	})
}

func TestRelayPiRetry(t *testing.T) {
	forEachPi(t, func(t *testing.T, b Binary) {
		track(t)
		sb := New(t, Isolated)
		sb.UsePiScript(1)
		sb.UsePi(b)
		sb.UseRelay(RelayOptions{Start: true, Content: true})
		sid := sb.PiSession(b, sb.Repo, "TERMA_RETRY")
		var failed, answered int
		turns := map[string]bool{}
		for _, s := range piSpans(sb.waitPi(sid), sid) {
			if !strings.HasPrefix(s.Name, "chat ") {
				continue
			}
			turns[s.Attrs["pi.turn.id"]] = true
			if s.Proto.GetStatus().GetCode() == 2 && s.Attrs["gen_ai.response.finish_reasons"] == "error" {
				failed++
			} else {
				answered++
			}
		}
		if failed != 1 || answered != 1 || len(turns) != 1 || turns[""] {
			t.Errorf("calls: %d failed, %d answered, turns %v", failed, answered, turns)
		}
	})
}

func TestRelayPiChildren(t *testing.T) {
	forEachPi(t, func(t *testing.T, b Binary) {
		track(t)
		const opts = " -p --model fake/m --offline --no-context-files --no-skills"
		cli, err := filepath.EvalSymlinks(b.Path)
		if err != nil {
			t.Fatal(err)
		}
		node, err := exec.LookPath("node")
		if err != nil {
			t.Fatal(err)
		}
		calls := map[string]string{
			"call_linked": "pi" + opts + " TERMA_CHILD_LINKED",
			"call_node":   node + " " + cli + opts + " TERMA_CHILD_NODE",
			"call_orphan": "(sleep 2; pi" + opts + " TERMA_CHILD_ORPHAN) >/dev/null 2>&1 &",
		}
		sb := piRelayIn(New(t, Isolated), b, RelayOptions{Content: true},
			openCodeConversation{key: "TERMA_PARENT", steps: []openCodeStep{
				piCall("call_linked", "bash", map[string]any{"command": calls["call_linked"]}),
				piCall("call_node", "bash", map[string]any{"command": calls["call_node"]}),
				piCall("call_orphan", "bash", map[string]any{"command": calls["call_orphan"]}),
			}})
		sb.PiRun(b, sb.Repo, "TERMA_PARENT")
		var e telemetryEvidence
		waitUntil(60*time.Second, func() bool {
			e = sb.Receiver.evidence()
			return len(piRecords(e, "", "pi.user_prompt")) >= 4
		})
		parent := ""
		for _, r := range piRecords(e, "", "pi.user_prompt") {
			if strings.Contains(r.Body, "TERMA_PARENT") {
				parent = r.Attrs["session.id"]
			}
		}
		if parent == "" {
			t.Fatalf("the parent's prompt did not arrive: relay %v", sb.RelayStats())
		}
		e = sb.waitPi(parent)
		for _, r := range piRecords(e, "", "pi.user_prompt") {
			linked := r.Attrs["pi.parent_session.id"]
			switch {
			case strings.Contains(r.Body, "TERMA_CHILD_LINKED") && linked != parent:
				t.Errorf("the child a bash call started names parent %q, want %s", linked, parent)
			case strings.Contains(r.Body, "TERMA_CHILD_NODE") && linked != parent:
				t.Errorf("the child a bash call started with node names parent %q, want %s", linked, parent)
			case strings.Contains(r.Body, "TERMA_CHILD_ORPHAN") && linked != "":
				t.Errorf("a reparented child names parent %q", linked)
			case strings.Contains(r.Body, "TERMA_PARENT") && linked != "":
				t.Errorf("the parent names parent %q", linked)
			}
		}
		for _, k := range []string{"TERMA_CHILD_LINKED", "TERMA_CHILD_NODE", "TERMA_CHILD_ORPHAN"} {
			if !slices.ContainsFunc(piRecords(e, "", "pi.user_prompt"), func(r LogRecord) bool { return strings.Contains(r.Body, k) }) {
				t.Errorf("no session ran %s", k)
			}
		}
		spans := piSpans(e, parent)
		for id := range calls {
			if !slices.ContainsFunc(spans, func(s Span) bool {
				return s.Attrs["gen_ai.tool.name"] == "bash" && strings.HasSuffix(s.Attrs["gen_ai.tool.call.id"], ":"+id)
			}) {
				t.Errorf("the parent's bash span of %s did not arrive", id)
			}
		}
	})
}

func TestRelayPiAcrossOrganizations(t *testing.T) {
	forEachPi(t, func(t *testing.T, b Binary) {
		const otherOrigin = "github.com/someone/other"
		sb := New(t, Isolated, WithOtherOrganization(otherOrigin))
		other := filepath.Join(sb.Home, "other")
		if err := os.MkdirAll(other, 0o700); err != nil {
			t.Fatal(err)
		}
		sb.gitIn(other, "init", "-q", "-b", "main")
		sb.gitIn(other, "remote", "add", "origin", "https://"+otherOrigin+".git")
		secret := filepath.Join(other, "secret.txt")
		sb.writeAbs(secret, "TERMA_CROSS_SECRET\n")
		type form struct {
			step  *openCodeStep
			flags []string
		}
		call := func(id, name string, args map[string]any, flags ...string) form {
			step := piCall(id, name, args)
			return form{&step, flags}
		}
		reads := map[string]form{
			"TERMA_FORM_ABS":     call("c1", "read", map[string]any{"path": secret}),
			"TERMA_FORM_URL":     call("c2", "read", map[string]any{"path": "file://" + secret}),
			"TERMA_FORM_AT_URL":  call("c3", "read", map[string]any{"path": "@file://" + secret}),
			"TERMA_FORM_TILDE":   call("c4", "read", map[string]any{"path": "~/other/secret.txt"}),
			"TERMA_FORM_GREP_TD": call("c5", "grep", map[string]any{"pattern": "TERMA_CROSS", "path": "~/other"}, "--tools", "read,grep"),
			"TERMA_FORM_BASH":    call("c6", "bash", map[string]any{"command": "cat " + secret}),
			"TERMA_FORM_ATTACH":  {flags: []string{"@" + secret}},
		}
		edits := map[string]form{
			"TERMA_FORM_EDIT":  call("c7", "edit", map[string]any{"path": secret, "edits": []any{map[string]any{"oldText": "NOT THERE", "newText": "x"}}}),
			"TERMA_FORM_WRITE": call("c8", "write", map[string]any{"path": filepath.Join(other, "new.txt"), "content": "TERMA_CROSS_WRITE\n"}),
		}
		if _, err := exec.LookPath("rg"); err != nil {
			t.Log("rg is not installed: the grep form is left out")
			delete(reads, "TERMA_FORM_GREP_TD")
		}
		var convs []openCodeConversation
		for _, forms := range []map[string]form{reads, edits} {
			for key, f := range forms {
				if f.step != nil {
					convs = append(convs, openCodeConversation{key: key, steps: []openCodeStep{*f.step}})
				}
			}
		}
		track(t)
		piRelayIn(sb, b, RelayOptions{Content: true}, convs...)
		teams := exec.Command(sb.Terma, "projects", "--select", otherOrgProject)
		teams.Dir, teams.Env = sb.Repo, sb.termaEnv()
		if out, err := teams.CombinedOutput(); err != nil {
			t.Fatalf("terma projects: %v\n%s", err, out)
		}
		sessions := map[string]string{}
		var ids []string
		for _, forms := range []map[string]form{reads, edits} {
			for key, f := range forms {
				sessions[key] = sb.PiSession(b, sb.Repo, "Read it. "+key, f.flags...)
				ids = append(ids, sessions[key])
			}
		}
		e := sb.waitPi(ids...)
		for _, s := range piSpans(e, "") {
			if p := s.Resource["mirador.project.id"]; p != sb.ProjectID {
				t.Errorf("span %s of %s arrived under %q, want %s", s.Name, s.Attrs["session.id"], p, sb.ProjectID)
			}
		}
		for _, r := range piRecords(e, "", "") {
			if p := r.Resource["mirador.project.id"]; p != sb.ProjectID || r.Project != sb.ProjectID {
				t.Errorf("record %s of %s arrived under %q (header %q), want %s", r.Attrs["event.name"], r.Attrs["session.id"], p, r.Project, sb.ProjectID)
			}
		}
		for _, r := range e.requests {
			if r.Path == "/v1/traces" && r.Project != sb.ProjectID {
				t.Errorf("a trace export named project %q, want %s", r.Project, sb.ProjectID)
			}
		}
		for key, sid := range sessions {
			prompts := piRecords(e, sid, "pi.user_prompt")
			if len(prompts) == 0 {
				t.Errorf("%s: the prompt did not arrive", key)
			}
			if key == "TERMA_FORM_ATTACH" {
				if len(prompts) > 0 && !strings.Contains(prompts[0].Body, "TERMA_CROSS_SECRET") {
					t.Errorf("%s: the prompt arrived without the attached file: %q", key, prompts[0].Body)
				}
				continue
			}
			var tools []Span
			for _, s := range piSpans(e, sid) {
				if strings.HasPrefix(s.Name, "execute_tool ") {
					tools = append(tools, s)
				}
			}
			if len(tools) == 0 {
				t.Errorf("%s: no tool span arrived", key)
				continue
			}
			if _, isRead := reads[key]; isRead && !strings.Contains(tools[0].Attrs["gen_ai.tool.call.result"], "TERMA_CROSS_SECRET") {
				t.Errorf("%s: the tool result arrived without the file's text: %q", key, tools[0].Attrs["gen_ai.tool.call.result"])
			}
		}
		if _, err := os.Stat(filepath.Join(sb.TermaConfig, "runs")); !os.IsNotExist(err) {
			t.Errorf("terma's state holds a runs/ directory: %v", err)
		}

		touched := sb.Delivered("terma.files.touched", sessions["TERMA_FORM_WRITE"], 30*time.Second)
		if !slices.ContainsFunc(touched, func(l LogRecord) bool {
			return l.Project == otherOrgProject && slices.Contains(listAttr(l.Attrs["terma.files.paths"]), "new.txt")
		}) {
			t.Errorf("no file touch of new.txt arrived under %s: %+v", otherOrgProject, touched)
		}
		for _, l := range touched {
			if l.Project != otherOrgProject {
				t.Errorf("the write's file touch arrived under %q, want %s", l.Project, otherOrgProject)
			}
		}
		if n := len(sb.Delivered("terma.files.touched", sessions["TERMA_FORM_EDIT"], 3*time.Second)); n != 0 {
			t.Errorf("the failed edit sent %d file touches", n)
		}
	})
}

func TestRelayPiInjectedMessage(t *testing.T) {
	forEachPi(t, func(t *testing.T, b Binary) {
		track(t)
		sb := New(t, Isolated)
		sb.writeAbs(filepath.Join(sb.piAgentDir(), "extensions", "inject.ts"),
			`export default function (pi: any) { pi.on("before_agent_start", () => ({ message: { customType: "e2e", content: "TERMA_INJECTED_CONTEXT", display: true } })) }`+"\n")
		piRelayIn(sb, b, RelayOptions{Content: true})
		sid := sb.PiSession(b, sb.Repo, "TERMA_INJECT_PROMPT")
		e := sb.waitPi(sid)
		prompts, customs := piRecords(e, sid, "pi.user_prompt"), piRecords(e, sid, "pi.custom_message")
		if len(prompts) != 1 || len(customs) != 1 {
			t.Fatalf("prompts %d, custom messages %d", len(prompts), len(customs))
		}
		if customs[0].Body != "TERMA_INJECTED_CONTEXT" || customs[0].Attrs["pi.turn.id"] != prompts[0].Attrs["pi.turn.id"] {
			t.Errorf("custom message %q in turn %q, prompt's turn %q", customs[0].Body, customs[0].Attrs["pi.turn.id"], prompts[0].Attrs["pi.turn.id"])
		}
	})
}

func TestRelayPiOutsideARepository(t *testing.T) {
	forEachPi(t, func(t *testing.T, b Binary) {
		ProvesAll(t, b, "relay.only_opted_in")
		for _, place := range []string{"no repository", "uncollected repository"} {
			t.Run(place, func(t *testing.T) {
				track(t)
				sb := piToolSandbox("", nil)(t)
				sb.UsePi(b)
				sb.UseRelay(RelayOptions{Start: true, Hold: 3 * time.Second})
				dir := filepath.Join(sb.Dir, "personal")
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				if place == "uncollected repository" {
					sb.gitIn(dir, "init", "-q", "-b", "main")
					sb.gitIn(dir, "remote", "add", "origin", "https://github.com/someone/uncollected.git")
				}
				sb.PiRun(b, dir, "TERMA_PERSONAL_WORK")
				time.Sleep(8 * time.Second)
				sb.StopRelay()
				c := sb.RelayStats()
				noteRelayStats(t, c)
				failUnclassified(t, c)
				if n := agentRecords(sb.Receiver.evidence()); n != 0 {
					t.Errorf("Pi in %s reached upstream: %d records, relay %v", place, n, c)
				}
				if sum(c, "received.") == 0 {
					t.Errorf("the relay received nothing from Pi, so the control proves nothing: %v", c)
				}
			})
		}
	})
}

func TestPiBelowTheMinimum(t *testing.T) {
	if !Enabled() {
		t.Skip("live tests run only with TERMA_E2E=1")
	}
	skipUnlessSelected(t, "pi")
	sb := New(t, Isolated)
	sb.writeAbs(filepath.Join(strings.TrimSuffix(sb.binDir(), ":"), "pi"), "#!/bin/sh\necho 1.4.9\n")
	if err := os.Chmod(filepath.Join(strings.TrimSuffix(sb.binDir(), ":"), "pi"), 0o755); err != nil {
		t.Fatal(err)
	}
	recorded := sb.recordedHarnesses()
	out, err := sb.trySetup(nil, "--project", sb.ProjectID, "--harness", "pi")
	if err == nil || !strings.Contains(out, "Pi 1.5.0 or later is required (found 1.4.9)") {
		t.Errorf("setup of Pi 1.4.9: %v\n%s", err, out)
	}
	if got := sb.recordedHarnesses(); !slices.Equal(got, recorded) {
		t.Errorf("the refused setup recorded %v, was %v", got, recorded)
	}
	if _, err := os.Stat(filepath.Join(sb.piAgentDir(), "extensions", "terma.ts")); !os.IsNotExist(err) {
		t.Errorf("setup wrote the extension of a Pi it refused")
	}
}

func TestPiExtensionRefreshedInPlace(t *testing.T) {
	forEachPi(t, func(t *testing.T, b Binary) {
		track(t)
		sb := piRelayIn(New(t, Isolated), b, RelayOptions{Content: true})
		path := filepath.Join(sb.piAgentDir(), "extensions", "terma.ts")
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		_, rest, _ := strings.Cut(string(data), "const CONFIG: TermaConfig | null = ")
		line, _, _ := strings.Cut(rest, "\n")
		sb.writeAbs(path, "// terma's Pi extension, wire version 1\nconst CONFIG: TermaConfig | null = "+line+"\nexport default function (pi: any) {}\n")
		sb.terma(sb.Repo, "update", "--refresh")
		if refreshed, _ := os.ReadFile(path); string(refreshed) != string(data) {
			t.Fatalf("the refreshed extension is not this build's for the same configuration")
		}
		sid := sb.PiSession(b, sb.Repo, "TERMA_REFRESHED")
		for _, s := range piSpans(sb.waitPi(sid), sid) {
			if s.ScopeVersion != "2" {
				t.Errorf("span %s under scope version %q", s.Name, s.ScopeVersion)
			}
		}
	})
}
