package history

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/builtin"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/delivery"
	"github.com/miradorlabs/terma-cli/internal/hooks/dispatch"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
	"github.com/miradorlabs/terma-cli/internal/relay"
	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

const (
	museEqRoot    = "01a23d83-f8cd-7f70-952f-029d765f315f"
	museEqChild   = "ce6a667b-e307-7e8b-836c-96c48230dca3"
	museEqExcl    = "call_01a23d8404bc03"
	museEqAccount = "1111111111111111"
)

var museEqStrip = []string{
	semconv.SessionIDKey, semconv.TermaSessionHistoricalKey, semconv.TermaEvidenceSourceKey, semconv.ServiceVersionKey,
	semconv.TermaVersionKey, semconv.MiradorProjectIDKey, semconv.TermaUserIDKey, semconv.TermaWorkingDirectoryKey,
	semconv.TermaRepositoryRootKey, semconv.VCSRefHeadNameKey, hookrun.AttrProjectID,
}

var museEqResourceVCS = []string{semconv.VCSOwnerNameKey, semconv.VCSRepositoryNameKey, semconv.VCSProviderNameKey}

type museEqRec struct {
	Name, Session string
	Attrs         map[string]any
}

func museEqValue(key string, v any) any {
	switch x := v.(type) {
	case string:
		var decoded any
		if key == semconv.GenAIToolCallArgumentsKey && json.Unmarshal([]byte(x), &decoded) == nil {
			return decoded
		}
		return x
	case int:
		return float64(x)
	case int64:
		return float64(x)
	case []string:
		out := make([]any, len(x))
		for i, s := range x {
			out[i] = s
		}
		return out
	}
	return v
}

func museEqAny(v *commonpb.AnyValue) any {
	switch x := v.GetValue().(type) {
	case *commonpb.AnyValue_StringValue:
		return x.StringValue
	case *commonpb.AnyValue_BoolValue:
		return x.BoolValue
	case *commonpb.AnyValue_IntValue:
		return x.IntValue
	case *commonpb.AnyValue_DoubleValue:
		return x.DoubleValue
	case *commonpb.AnyValue_ArrayValue:
		out := make([]any, 0, len(x.ArrayValue.GetValues()))
		for _, item := range x.ArrayValue.GetValues() {
			out = append(out, museEqAny(item))
		}
		return out
	case *commonpb.AnyValue_KvlistValue:
		out := map[string]any{}
		for _, kv := range x.KvlistValue.GetValues() {
			out[kv.GetKey()] = museEqAny(kv.GetValue())
		}
		return out
	}
	return nil
}

func museEqCanon(recs []museEqRec) []string {
	out := make([]string, 0, len(recs))
	for _, r := range recs {
		attrs := map[string]any{}
		for k, v := range r.Attrs {
			if !slices.Contains(museEqStrip, k) && !slices.Contains(museEqResourceVCS, k) {
				attrs[k] = museEqValue(k, v)
			}
		}
		b, _ := json.Marshal(museEqRec{Name: r.Name, Session: r.Session, Attrs: attrs})
		out = append(out, string(b))
	}
	slices.Sort(out)
	return out
}

func museEqCompare(live, hist []museEqRec) []string {
	var violations []string
	l, h := museEqCanon(live), museEqCanon(hist)
	for _, s := range l {
		if i := slices.Index(h, s); i >= 0 {
			h = slices.Delete(h, i, i+1)
			continue
		}
		violations = append(violations, "live only: "+s)
	}
	for _, s := range h {
		violations = append(violations, "history only: "+s)
	}
	return violations
}

func museEqSetup(t *testing.T, prompts, tools bool) (repoA string, st routing.State, data, configDir string) {
	t.Helper()
	home := t.TempDir()
	data = filepath.Join(home, "data")
	for k, v := range map[string]string{"HOME": home, "USERPROFILE": home, "XDG_DATA_HOME": data, "XDG_CONFIG_HOME": filepath.Join(home, "config"),
		"CLAUDE_CONFIG_DIR": filepath.Join(home, "claude"), "CODEX_HOME": filepath.Join(home, "codex"), "COPILOT_HOME": filepath.Join(home, "copilot"),
		"GROK_HOME": filepath.Join(home, "grok"), "T3CODE_HOME": filepath.Join(home, "t3"),
		"PI_CODING_AGENT_DIR": "", "PI_CONFIG_DIR": "", "PI_CODING_AGENT_SESSION_DIR": "", "OPENCODE_DB": ""} {
		t.Setenv(k, v)
	}
	repoA, repoB := hookruntest.InitRepo(t), hookruntest.InitRepo(t)
	for _, rel := range []string{"README.md", "src/hello.txt", "src/alpha.txt", "src/notes.txt", "src/child-note.txt", "missing.txt"} {
		hookruntest.WriteFile(t, repoA, rel, "made-up\n")
	}
	hookruntest.WriteFile(t, repoB, "secret.txt", "made-up\n")
	excluded, _ := json.Marshal(filepath.Join(repoB, "secret.txt"))
	ms, _ := hex.DecodeString(strings.ReplaceAll(museEqRoot, "-", "")[:12])
	var at int64
	for _, b := range ms {
		at = at<<8 | int64(b)
	}
	day := time.UnixMilli(at).Local()
	dir := filepath.Join(data, "muse", "sessions", day.Format("2006"), day.Format("01"), day.Format("02"), museEqRoot)
	src := filepath.Join("..", "agents", "muse", "testdata", "sessions", museEqRoot)
	for _, rel := range []string{"session.jsonl", filepath.Join("subagent", museEqChild, "session.jsonl")} {
		raw, err := os.ReadFile(filepath.Join(src, rel))
		if err != nil {
			t.Fatal(err)
		}
		text := strings.ReplaceAll(string(raw), "/work/widgets", hookruntest.InJSON(repoA))
		text = strings.ReplaceAll(text, `\"path\":\"README.md\"`, `\"path\":`+strings.ReplaceAll(string(excluded), `"`, `\"`))
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, rel)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, rel), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var err error
	st, err = routing.Create(t.TempDir(), "default", museEqAccount, func(s *routing.State) error {
		_, err := s.Select(routing.Project{OrganizationID: "orgA", AuthURL: "https://api.example.com", ProjectID: "project-a", Policy: config.Policy{
			Mode: config.ModeRepo, Repositories: []string{"github.com/acme/" + filepath.Base(repoA)}, IncludePrompts: prompts, IncludeToolContent: tools,
			Revision: 1, FetchedAt: time.Now().UTC(), ProjectID: "project-a", OrganizationID: "orgA", AuthURL: "https://api.example.com"}})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	configDir = t.TempDir()
	if err := config.UpdateProfile(configDir, config.DefaultProfile, func(p *config.Profile) { p.Harnesses = []string{"muse"} }); err != nil {
		t.Fatal(err)
	}
	return repoA, st, data, configDir
}

func museEqLive(t *testing.T, reg *agents.Registry, st routing.State, data, configDir string) []museEqRec {
	t.Helper()
	stateDir := t.TempDir()
	hookruntest.RelayOn(t, stateDir)
	sp, err := hookruntest.OpenSpool(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	deps := dispatch.Deps{ConfigDir: configDir, StateDir: stateDir, Agents: reg,
		Profile: func() dispatch.Profile {
			return dispatch.Profile{Agents: []string{"muse"}, Routing: hookrun.NewRouting("default", &st), Account: museEqAccount}
		},
		Spool: func() *spool.Spool { return sp }, Flush: func() {}, Detach: func(string, ...string) {},
		HistoryDone: func(string, string, string, string, string) (map[string]int64, bool) { return nil, false },
	}
	getenv := func(k string) string {
		return map[string]string{"MUSE_SESSION_ID": museEqRoot, "XDG_DATA_HOME": data}[k]
	}
	for _, event := range []string{"muse-session-start", "muse-post-tool-batch", "muse-stop"} {
		var out strings.Builder
		if status := dispatch.Run(context.Background(), deps, dispatch.Request{Event: event, Cwd: t.TempDir(), Stdin: strings.NewReader(`{}`),
			Stdout: &out, Stderr: &out, Version: "test", Getenv: getenv}); status != 0 {
			t.Fatalf("%s: status %d: %s", event, status, out.String())
		}
	}
	router := delivery.Router{ConfigDir: configDir, StateDir: stateDir, Consent: func(tool string, c hookrun.Consent) bool {
		a, ok := reg.ForTool(tool)
		consent, isConsent := a.(agents.ContentConsent)
		return ok && isConsent && consent.ContentConsented(c)
	}}
	var recs []museEqRec
	for _, e := range hookruntest.Spooled(t, sp) {
		if out, ok := router.Outgoing(st.Projects[0].Policy, "project-a", e); ok {
			recs = append(recs, museEqRec{Name: out.Name, Session: out.SessionID, Attrs: out.Attrs})
		}
	}
	return recs
}

func museEqHistory(t *testing.T, src agents.HistorySource, st routing.State) ([]museEqRec, map[string]any) {
	t.Helper()
	ctx := context.Background()
	files, err := src.DiscoverHistory(ctx, agents.HistoryDiscoverOptions{})
	if err != nil || len(files) != 1 {
		t.Fatalf("discovered %d muse sessions: %v", len(files), err)
	}
	resolver := newCwdResolver(st, "", false, "", "", time.Now())
	var recs []museEqRec
	resource := map[string]any{}
	err = src.ReadHistory(ctx, files[0], agents.HistoryReadOptions{IncludeSupplemental: true, AdmitPath: resolver.admitPath(st.Projects[0].EnrollmentID)}, func(seg agents.HistorySegment) error {
		target, ok, reason := resolver.resolve(ctx, seg)
		if !ok {
			return fmt.Errorf("segment not routed: %s", reason)
		}
		prepared, _ := PrepareSegment(seg, nil, target.Project.Policy, relay.StampOptions{ProjectID: target.Project.ProjectID, Version: "test", Checkout: target.Checkout})
		for _, rl := range prepared.Logs.GetResourceLogs() {
			for _, kv := range rl.GetResource().GetAttributes() {
				if slices.Contains(museEqResourceVCS, kv.GetKey()) {
					resource[kv.GetKey()] = museEqAny(kv.GetValue())
				}
			}
			for _, sl := range rl.GetScopeLogs() {
				for _, lr := range sl.GetLogRecords() {
					r := museEqRec{Name: lr.GetEventName(), Attrs: map[string]any{}}
					for _, kv := range lr.GetAttributes() {
						r.Attrs[kv.GetKey()] = museEqAny(kv.GetValue())
					}
					r.Session, _ = r.Attrs[semconv.SessionIDKey].(string)
					recs = append(recs, r)
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return recs, resource
}

func museEqCount(recs []museEqRec, match func(museEqRec) bool) int {
	n := 0
	for _, r := range recs {
		if match(r) {
			n++
		}
	}
	return n
}

func TestMuseLiveHooksMatchHistoryPrepareSegment(t *testing.T) {
	reg := builtin.Agents("")
	src, ok := reg.Find[agents.HistorySource]("muse")
	a, found := reg.Lookup("muse")
	if !ok || !found {
		t.Fatal("muse is not registered as a history source")
	}
	for _, event := range []string{"muse-session-start", "muse-post-tool-batch", "muse-stop"} {
		if a.Events()[event] == nil {
			t.Fatalf("muse registers no %s handler", event)
		}
	}
	for _, pol := range []struct{ prompts, tools bool }{{false, false}, {true, false}, {false, true}, {true, true}} {
		t.Run(fmt.Sprintf("prompts=%v,tools=%v", pol.prompts, pol.tools), func(t *testing.T) {
			repoA, st, data, configDir := museEqSetup(t, pol.prompts, pol.tools)
			live := museEqLive(t, reg, st, data, configDir)
			hist, resource := museEqHistory(t, src, st)
			for _, v := range museEqCompare(live, hist) {
				t.Error(v)
			}
			for _, r := range live {
				for _, k := range museEqResourceVCS {
					if r.Name == semconv.TermaFilesTouchedEvent && r.Attrs[k] != resource[k] {
						t.Errorf("live files touched %s = %v, history resource %v", k, r.Attrs[k], resource[k])
					}
				}
			}
			if len(resource) != len(museEqResourceVCS) {
				t.Errorf("history resource vcs attributes %v", resource)
			}
			isName := func(name string) func(museEqRec) bool { return func(r museEqRec) bool { return r.Name == name } }
			withArgs := func(r museEqRec) bool { return r.Attrs[semconv.GenAIToolCallArgumentsKey] != nil }
			excluded := func(r museEqRec) bool {
				return r.Attrs[semconv.GenAIToolCallIDKey] == museEqExcl && (r.Name == semconv.TermaToolResultEvent || withArgs(r))
			}
			child := func(r museEqRec) bool {
				return r.Session == museEqChild && r.Attrs[semconv.TermaSessionParentIDKey] == museEqRoot
			}
			checkout := func(r museEqRec) bool {
				return r.Name == semconv.TermaFilesTouchedEvent && r.Attrs[semconv.TermaCheckoutIDKey] == hookruntest.CheckoutID(repoA)
			}
			for side, recs := range map[string][]museEqRec{"live": live, "history": hist} {
				wantArgs, wantResults, wantText := 0, 0, 0
				if pol.tools {
					wantArgs, wantResults = 13, 13
				}
				if pol.prompts {
					wantText = 3
				}
				for _, c := range []struct {
					what      string
					got, want int
				}{
					{"tool calls", museEqCount(recs, isName(semconv.TermaToolCallEvent)), 15},
					{"tool calls with args", museEqCount(recs, withArgs), wantArgs},
					{"tool results", museEqCount(recs, isName(semconv.TermaToolResultEvent)), wantResults},
					{"excluded repoB content", museEqCount(recs, excluded), 0},
					{"files touched", museEqCount(recs, isName(semconv.TermaFilesTouchedEvent)), 4},
					{"files touched in repoA's checkout", museEqCount(recs, checkout), 4},
					{"child records linked to the parent", min(1, museEqCount(recs, child)), 1},
					{"model calls", museEqCount(recs, isName(semconv.TermaModelCallEvent)), 7},
					{"prompts", museEqCount(recs, isName(semconv.TermaUserMessageEvent)), 3},
					{"prompt texts", museEqCount(recs, func(r museEqRec) bool {
						return r.Name == semconv.TermaUserMessageEvent && r.Attrs[semconv.TermaMessageTextKey] != nil
					}), wantText},
					{"replies", museEqCount(recs, isName(semconv.TermaAssistantMessageEvent)), wantText},
				} {
					if c.got != c.want {
						t.Errorf("%s: %s = %d, want %d", side, c.what, c.got, c.want)
					}
				}
			}
		})
	}
}

func TestMuseEquivalenceCheckerRejectsViolations(t *testing.T) {
	base := []museEqRec{
		{Name: semconv.TermaToolCallEvent, Session: museEqRoot, Attrs: map[string]any{semconv.GenAIToolCallIDKey: "c1", semconv.GenAIToolCallArgumentsKey: `{"path":"a.go"}`}},
		{Name: semconv.TermaModelCallEvent, Session: museEqChild, Attrs: map[string]any{semconv.TermaSessionParentIDKey: museEqRoot, "gen_ai.usage.output_tokens": int64(7)}},
	}
	changed := []museEqRec{base[0], base[1]}
	changed[0].Attrs = map[string]any{semconv.GenAIToolCallIDKey: "c1", semconv.GenAIToolCallArgumentsKey: `{"path":"b.go"}`}
	same := []museEqRec{{Name: base[0].Name, Session: museEqRoot, Attrs: map[string]any{semconv.GenAIToolCallIDKey: "c1", semconv.GenAIToolCallArgumentsKey: `{ "path": "a.go" }`, semconv.TermaVersionKey: "x"}},
		{Name: base[1].Name, Session: museEqChild, Attrs: map[string]any{semconv.TermaSessionParentIDKey: museEqRoot, "gen_ai.usage.output_tokens": float64(7)}}}
	if v := museEqCompare(base, same); len(v) != 0 {
		t.Errorf("canonically equal records rejected: %v", v)
	}
	for name, hist := range map[string][]museEqRec{"changed arg": changed, "missing record": base[:1], "extra record": append(slices.Clone(base), base[1])} {
		if v := museEqCompare(base, hist); len(v) == 0 {
			t.Errorf("%s accepted", name)
		}
	}
}
