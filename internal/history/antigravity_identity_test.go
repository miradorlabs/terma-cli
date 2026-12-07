package history

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/builtin"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/delivery"
	"github.com/miradorlabs/terma-cli/internal/gitx"
	"github.com/miradorlabs/terma-cli/internal/hooks/dispatch"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
	"github.com/miradorlabs/terma-cli/internal/relay"
	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

var agyIdentityKeys = []string{semconv.VCSOwnerNameKey, semconv.VCSRepositoryNameKey, semconv.VCSProviderNameKey}

type agyIdentityRec struct {
	name   string
	origin string
	attrs  map[string]any
}

func agyIdentityLive(t *testing.T, reg *agents.Registry, st routing.State, id, repo, appData string) []agyIdentityRec {
	t.Helper()
	configDir, stateDir := t.TempDir(), t.TempDir()
	if err := config.UpdateProfile(configDir, config.DefaultProfile, func(p *config.Profile) { p.Harnesses = []string{"antigravity"} }); err != nil {
		t.Fatal(err)
	}
	hookruntest.RelayOn(t, stateDir)
	sp, err := hookruntest.OpenSpool(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	deps := dispatch.Deps{ConfigDir: configDir, StateDir: stateDir, Agents: reg,
		Profile: func() dispatch.Profile {
			return dispatch.Profile{Agents: []string{"antigravity"}, Routing: hookrun.NewRouting("default", &st), Account: museEqAccount}
		},
		Spool: func() *spool.Spool { return sp }, Flush: func() {}, Detach: func(string, ...string) {},
		HistoryDone: func(string, string, string, string, string) (map[string]int64, bool) { return nil, false },
	}
	db := filepath.Join(appData, "conversations", id+".db")
	if err := os.MkdirAll(filepath.Dir(db), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(db, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	transcript := filepath.Join(appData, "brain", id, ".system_generated", "logs", "transcript_full.jsonl")
	steps, err := os.ReadFile(transcript)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(transcript, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(map[string]any{"conversationId": id, "workspacePaths": []string{repo}, "transcriptPath": db, "modelName": "m", "invocationNum": 1, "initialNumSteps": 0})
	for _, event := range []string{"antigravity-pre-invocation", "antigravity-post-invocation"} {
		if event == "antigravity-post-invocation" {
			if err := os.WriteFile(transcript, steps, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		var out strings.Builder
		if status := dispatch.Run(context.Background(), deps, dispatch.Request{Event: event, Cwd: filepath.Join(filepath.Dir(appData), "config"), Stdin: strings.NewReader(string(body)),
			Stdout: &out, Stderr: &out, Version: "test", Getenv: func(string) string { return "" }}); status != 0 {
			t.Fatalf("%s: status %d: %s", event, status, out.String())
		}
	}
	router := delivery.Router{ConfigDir: configDir, StateDir: stateDir, Consent: func(tool string, c hookrun.Consent) bool {
		a, ok := reg.ForTool(tool)
		consent, isConsent := a.(agents.ContentConsent)
		return ok && isConsent && consent.ContentConsented(c)
	}}
	var recs []agyIdentityRec
	for _, e := range hookruntest.Spooled(t, sp) {
		if out, ok := router.Outgoing(st.Projects[0].Policy, st.Projects[0].ProjectID, e); ok {
			recs = append(recs, agyIdentityRec{name: out.Name, origin: out.Repository.Origin, attrs: out.Attrs})
		}
	}
	return recs
}

func agyIdentityHistory(t *testing.T, src agents.HistorySource, st routing.State) ([]agyIdentityRec, []map[string]any) {
	t.Helper()
	ctx := context.Background()
	files, err := src.DiscoverHistory(ctx, agents.HistoryDiscoverOptions{})
	if err != nil || len(files) != 1 {
		t.Fatalf("discovered %d antigravity sessions: %v", len(files), err)
	}
	resolver := newCwdResolver(st, "", false, "", "", time.Now())
	var recs []agyIdentityRec
	var resources []map[string]any
	err = src.ReadHistory(ctx, files[0], agents.HistoryReadOptions{IncludeSupplemental: true, AdmitPath: resolver.admitPath(st.Projects[0].EnrollmentID)}, func(seg agents.HistorySegment) error {
		target, ok, reason := resolver.resolve(ctx, seg)
		if !ok {
			t.Errorf("segment not routed: %s", reason)
			return nil
		}
		prepared, _ := PrepareSegment(seg, nil, target.Project.Policy, relay.StampOptions{ProjectID: target.Project.ProjectID, Version: "test", Checkout: target.Checkout})
		for _, rl := range prepared.Logs.GetResourceLogs() {
			res := map[string]any{}
			for _, kv := range rl.GetResource().GetAttributes() {
				res[kv.GetKey()] = museEqAny(kv.GetValue())
			}
			resources = append(resources, res)
			for _, sl := range rl.GetScopeLogs() {
				for _, lr := range sl.GetLogRecords() {
					r := agyIdentityRec{name: lr.GetEventName(), attrs: map[string]any{}}
					for _, kv := range lr.GetAttributes() {
						r.attrs[kv.GetKey()] = museEqAny(kv.GetValue())
					}
					recs = append(recs, r)
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return recs, resources
}

var agyIdentityEvents = []string{
	semconv.TermaUserMessageEvent, semconv.TermaModelCallEvent, semconv.TermaAssistantMessageEvent,
	semconv.TermaToolCallEvent, semconv.TermaToolResultEvent, semconv.TermaFilesTouchedEvent,
}

func agyIdentityCompared(name string) bool {
	return slices.Contains(agyIdentityEvents, name)
}

func agyIdentityString(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func checkAgyIdentity(live, history []agyIdentityRec, resources []map[string]any, checkout, url string) []string {
	var out []string
	if len(history) == 0 || len(resources) == 0 {
		out = append(out, "history uploaded no records")
	}
	for _, res := range resources {
		for _, k := range agyIdentityKeys {
			if v, _ := res[k].(string); v == "" {
				out = append(out, "history resource has no "+k)
			}
		}
		if got := res[semconv.VCSRepositoryURLFullKey]; got != url {
			out = append(out, "history resource "+semconv.VCSRepositoryURLFullKey+" = "+agyIdentityString(got)+", want "+url)
		}
	}
	counts := map[string]map[string]int{}
	for side, recs := range map[string][]agyIdentityRec{"live": live, "history": history} {
		counts[side] = map[string]int{}
		for _, r := range recs {
			if !agyIdentityCompared(r.name) {
				continue
			}
			counts[side][r.name]++
			if got, ok := r.attrs[semconv.VCSRepositoryURLFullKey]; ok && got != url {
				out = append(out, side+" "+r.name+" "+semconv.VCSRepositoryURLFullKey+" = "+agyIdentityString(got)+", want "+url)
			}
			if r.name != semconv.TermaFilesTouchedEvent {
				continue
			}
			if got := r.attrs[semconv.TermaCheckoutIDKey]; got != checkout {
				out = append(out, side+" files touched "+semconv.TermaCheckoutIDKey+" = "+agyIdentityString(got)+", want "+checkout)
			}
			if got := r.attrs[semconv.VCSRepositoryURLFullKey]; got != url {
				out = append(out, side+" files touched "+semconv.VCSRepositoryURLFullKey+" = "+agyIdentityString(got)+", want "+url)
			}
		}
	}
	for _, name := range agyIdentityEvents {
		if counts["live"][name] == 0 || counts["live"][name] != counts["history"][name] {
			out = append(out, name+": live sent "+strconv.Itoa(counts["live"][name])+", history "+strconv.Itoa(counts["history"][name]))
		}
	}
	for _, r := range live {
		if !agyIdentityCompared(r.name) {
			continue
		}
		got := map[string]any{}
		if r.name == semconv.TermaFilesTouchedEvent {
			for _, k := range agyIdentityKeys {
				got[k] = r.attrs[k]
			}
		} else if o, ok := gitx.ParseOrigin(r.origin); ok {
			got[semconv.VCSOwnerNameKey], got[semconv.VCSRepositoryNameKey], got[semconv.VCSProviderNameKey] = o.Owner, o.Name, o.Provider
		}
		for _, k := range agyIdentityKeys {
			for _, res := range resources {
				if got[k] != res[k] {
					out = append(out, "live "+r.name+" "+k+" = "+agyIdentityString(got[k])+", history resource "+agyIdentityString(res[k]))
				}
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func TestAntigravityLiveRepositoryIdentityMatchesHistoryResource(t *testing.T) {
	reg := builtin.Agents("")
	src, ok := reg.Find[agents.HistorySource]("antigravity")
	if !ok {
		t.Fatal("antigravity is not registered as a history source")
	}
	drv := antigravityConformanceDriver()
	e := newConfEnv(t, src, drv)
	e.write(filepath.Join(e.repoA, "edited.go"), "package a\n")
	id := confID("ID", 1)
	antigravityConfWrite(e, id, "", []antigravityConfStep{
		{"type": "USER_INPUT", "content": "edit"},
		antigravityConfPlanner(3, "", map[string]any{"name": "write_to_file", "args": map[string]any{"TargetFile": filepath.Join(e.repoA, "edited.go"), "CodeContent": "x"}},
			map[string]any{"name": "run_command", "args": map[string]any{"CommandLine": "go test"}}),
		{"source": "SYSTEM", "type": "CODE_ACTION", "status": "DONE"},
		antigravityConfGeneric("ok"),
		antigravityConfPlanner(4, "done"),
	})
	antigravityConfSummary(e, id, "", "", e.repoA, confRemoteA)
	st, err := routing.Create(t.TempDir(), "default", museEqAccount, func(s *routing.State) error {
		_, err := s.Select(routing.Project{OrganizationID: "org-a", AuthURL: "https://api.example.com", ProjectID: "project-a", Policy: config.Policy{
			Mode: config.ModeRepo, Repositories: []string{"github.com/org-a/app"}, IncludePrompts: true, IncludeToolContent: true,
			Revision: 1, FetchedAt: time.Now().UTC(), ProjectID: "project-a", OrganizationID: "org-a", AuthURL: "https://api.example.com"}})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	live := agyIdentityLive(t, reg, st, id, e.repoA, antigravityConfAppData(e))
	history, resources := agyIdentityHistory(t, src, st)
	for _, v := range checkAgyIdentity(live, history, resources, hookruntest.CheckoutID(e.repoA), "https://github.com/org-a/app") {
		t.Error(v)
	}
	for _, res := range resources {
		if res[semconv.VCSOwnerNameKey] != "org-a" || res[semconv.VCSRepositoryNameKey] != "app" || res[semconv.VCSProviderNameKey] != "github" {
			t.Errorf("history resource %v/%v on %v, want org-a/app on github", res[semconv.VCSOwnerNameKey], res[semconv.VCSRepositoryNameKey], res[semconv.VCSProviderNameKey])
		}
	}
}

func TestAntigravityIdentityCheckerRejectsViolations(t *testing.T) {
	const checkout, url, origin = "c0", "https://github.com/org-a/app", "github.com/org-a/app"
	res := func() []map[string]any {
		return []map[string]any{{semconv.VCSOwnerNameKey: "org-a", semconv.VCSRepositoryNameKey: "app", semconv.VCSProviderNameKey: "github", semconv.VCSRepositoryURLFullKey: url}}
	}
	ft := func(owner, co, u string) agyIdentityRec {
		return agyIdentityRec{name: semconv.TermaFilesTouchedEvent, origin: origin, attrs: map[string]any{semconv.VCSOwnerNameKey: owner, semconv.VCSRepositoryNameKey: "app", semconv.VCSProviderNameKey: "github", semconv.TermaCheckoutIDKey: co, semconv.VCSRepositoryURLFullKey: u}}
	}
	recs := func(o string, touched agyIdentityRec) []agyIdentityRec {
		var out []agyIdentityRec
		for _, name := range agyIdentityEvents {
			if name != semconv.TermaFilesTouchedEvent {
				out = append(out, agyIdentityRec{name: name, origin: o})
			}
		}
		return append(out, touched)
	}
	good := func() []agyIdentityRec { return recs(origin, ft("org-a", checkout, url)) }
	without := func(name string) []agyIdentityRec {
		return slices.DeleteFunc(good(), func(r agyIdentityRec) bool { return r.name == name })
	}
	badRes := res()
	badRes[0][semconv.VCSRepositoryURLFullKey] = "https://github.com/org-b/secret"
	for name, c := range map[string]struct {
		live, history []agyIdentityRec
		res           []map[string]any
		want          string
	}{
		"live message from another repo":       {recs("github.com/org-b/secret", ft("org-a", checkout, url)), good(), res(), `live terma.user.message vcs.owner.name = "org-b", history resource "org-a"`},
		"live files touched in another repo":   {recs(origin, ft("org-b", checkout, url)), good(), res(), `live terma.files.touched vcs.owner.name = "org-b"`},
		"live files touched other checkout":    {recs(origin, ft("org-a", "c1", url)), good(), res(), `live files touched terma.checkout.id = "c1", want c0`},
		"history files touched other checkout": {good(), recs("", ft("org-a", "c1", url)), res(), `history files touched terma.checkout.id = "c1", want c0`},
		"history files touched other url":      {good(), recs("", ft("org-a", checkout, "https://github.com/org-b/secret")), res(), `history files touched vcs.repository.url.full = "https://github.com/org-b/secret"`},
		"live files touched without url":       {recs(origin, ft("org-a", checkout, "")), good(), res(), `live files touched vcs.repository.url.full = "", want ` + url},
		"history resource with another url":    {good(), good(), badRes, `history resource vcs.repository.url.full = "https://github.com/org-b/secret"`},
		"history resource without vcs":         {good(), good(), []map[string]any{{}}, "history resource has no vcs.owner.name"},
		"live tool result dropped":             {without(semconv.TermaToolResultEvent), good(), res(), "terma.tool.result: live sent 0, history 1"},
		"live model call duplicated":           {append(good(), agyIdentityRec{name: semconv.TermaModelCallEvent, origin: origin}), good(), res(), "terma.model_call: live sent 2, history 1"},
		"no history files touched":             {good(), without(semconv.TermaFilesTouchedEvent), res(), "terma.files.touched: live sent 1, history 0"},
		"no live records":                      {nil, good(), res(), "terma.user.message: live sent 0, history 1"},
	} {
		got := checkAgyIdentity(c.live, c.history, c.res, checkout, url)
		if !slices.ContainsFunc(got, func(v string) bool { return strings.Contains(v, c.want) }) {
			t.Errorf("%s: want a violation containing %q, got %q", name, c.want, got)
		}
	}
	if got := checkAgyIdentity(good(), good(), res(), checkout, url); len(got) != 0 {
		t.Errorf("checker rejected valid output: %v", got)
	}
}
