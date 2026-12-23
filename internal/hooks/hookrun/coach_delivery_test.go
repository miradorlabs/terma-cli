package hookrun_test

import (
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"

	"github.com/miradorlabs/terma-cli/internal/coach"
	"github.com/miradorlabs/terma-cli/internal/delivery"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

func deliverGuide(t *testing.T, env hookrun.Env, id string) coach.Doc {
	t.Helper()
	hookruntest.CoachOn(t, env.StateDir)
	env.Stdout = io.Discard
	s, ok := env.OpenCoach("testharness", id)
	if !ok {
		t.Fatal("coach did not open")
	}
	written := ""
	if err := s.Start(coach.Profile{Harness: "testharness"}, func(guide string) error { written = guide; return nil }); err != nil || written == "" {
		t.Fatalf("no core delivered: %v", err)
	}
	return coach.Load(env.StateDir, "")
}

func guideAttrs(t *testing.T, events ...spool.Event) []map[string]*commonpb.AnyValue {
	t.Helper()
	logs, err := delivery.HookLogs(hookruntest.ProjectID, events...)
	if err != nil {
		t.Fatal(err)
	}
	var out []map[string]*commonpb.AnyValue
	for _, lr := range logs.GetResourceLogs()[0].GetScopeLogs()[0].GetLogRecords() {
		attrs := map[string]*commonpb.AnyValue{}
		for _, kv := range lr.GetAttributes() {
			attrs[kv.GetKey()] = kv.GetValue()
		}
		out = append(out, attrs)
	}
	return out
}

func TestHookRecordsCarryTheSessionsDeliveredGuide(t *testing.T) {
	root, dir, sp := hookruntest.Project(t)
	env := hookrun.Env{Cwd: root, StateDir: dir, Spool: sp, Policy: hookruntest.Admitting(root), Project: hookruntest.ProjectID}
	d := deliverGuide(t, env, "s1")
	r, ok := env.Open(t.Context(), "s1", root)
	if !ok {
		t.Fatal("repo not admitted")
	}
	env.EmitForSession(r, spool.Event{Name: semconv.TermaAssistantMessageEvent, SessionID: "s1", Attrs: map[string]any{semconv.GenAIMainAgentNameKey: "testharness"}})
	env.EmitForSession(r, spool.Event{Name: semconv.TermaAssistantMessageEvent, SessionID: "other", Attrs: map[string]any{semconv.GenAIMainAgentNameKey: "testharness"}})
	if err := env.Append(spool.Event{Name: semconv.TermaSessionTitleEvent, SessionID: "s1"}); err != nil {
		t.Fatal(err)
	}
	events := hookruntest.Spooled(t, sp)
	if len(events) != 3 {
		t.Fatalf("spooled %s", hookruntest.Names(events))
	}
	got := guideAttrs(t, events...)
	for _, i := range []int{0, 2} {
		attrs := got[i]
		if attrs[semconv.TermaGuideIDKey].GetStringValue() != d.ID || attrs[semconv.TermaGuideSourceKey].GetStringValue() != d.Source || d.Source != coach.SourceOverride {
			t.Errorf("record %d guide = %v", i, attrs)
		}
		if v, ok := attrs[semconv.TermaGuideVersionKey].GetValue().(*commonpb.AnyValue_IntValue); !ok || v.IntValue != int64(d.Version) {
			t.Errorf("record %d guide version = %v, want int %d", i, attrs[semconv.TermaGuideVersionKey], d.Version)
		}
	}
	for _, key := range []string{semconv.TermaGuideIDKey, semconv.TermaGuideVersionKey, semconv.TermaGuideSourceKey} {
		if _, ok := got[1][key]; ok {
			t.Errorf("a session with no delivered guide carries %s", key)
		}
	}
}

func TestHookRecordsCarryTheGuideInForceWhenTheyWereMade(t *testing.T) {
	root, dir, sp := hookruntest.Project(t)
	env := hookrun.Env{Cwd: root, StateDir: dir, Spool: sp, Policy: hookruntest.Admitting(root), Project: hookruntest.ProjectID, Now: time.Now().Add(time.Minute)}
	deliverGuide(t, env, "s1")
	first := env.Now
	env.Now = first.Add(time.Hour)
	path := filepath.Join(t.TempDir(), "coach.md")
	hookruntest.WriteFile(t, filepath.Dir(path), "coach.md", "<!-- terma-coach version: 11 -->\n<!-- section: core -->\nNew.\n")
	if _, err := coach.UseGuide(dir, path); err != nil {
		t.Fatal(err)
	}
	env.Stdout = io.Discard
	s, _ := env.OpenCoach("testharness", "s1")
	if err := s.Take(coach.Profile{Harness: "testharness"}, env.WriteCoach); err != nil {
		t.Fatal(err)
	}
	for _, at := range []time.Time{first.Add(-time.Second), first, env.Now.Add(-time.Second), env.Now, {}} {
		if err := env.Append(spool.Event{Time: at, Name: semconv.TermaAssistantMessageEvent, SessionID: "s1"}); err != nil {
			t.Fatal(err)
		}
	}
	for i, attrs := range guideAttrs(t, hookruntest.Spooled(t, sp)...) {
		if got, want := attrs[semconv.TermaGuideVersionKey].GetIntValue(), []int64{0, 10, 10, 11, 11}[i]; got != want {
			t.Errorf("record %d guide = v%d, want v%d", i, got, want)
		}
	}
}

func TestHookRecordsDoNotCarryAnotherAccountsGuide(t *testing.T) {
	const next = "2222222222222222"
	root, dir, sp := hookruntest.Project(t)
	env := hookrun.Env{Cwd: root, StateDir: dir, Spool: sp, Policy: hookruntest.Admitting(root), Project: hookruntest.ProjectID}
	deliverGuide(t, env, "s1")
	title := spool.Event{Name: semconv.TermaSessionTitleEvent, SessionID: "s1"}
	named := title
	named.Account = next
	if err := env.Append(title, named); err != nil {
		t.Fatal(err)
	}
	sp.Bind(next)
	if err := env.Append(title); err != nil {
		t.Fatal(err)
	}
	deliverGuide(t, env, "s1")
	if err := env.Append(title); err != nil {
		t.Fatal(err)
	}
	events := hookruntest.Spooled(t, sp)
	if len(events) != 4 {
		t.Fatalf("spooled %s", hookruntest.Names(events))
	}
	for i, want := range []struct {
		account string
		guide   bool
	}{{hookruntest.Account, true}, {next, false}, {next, false}, {next, true}} {
		_, got := events[i].Attrs[semconv.TermaGuideIDKey]
		if events[i].Account != want.account || got != want.guide {
			t.Errorf("record %d: account %q, guide %v; want %+v", i, events[i].Account, got, want)
		}
	}
}

func TestHookRecordsCarryNoGuideBeforeOneIsDelivered(t *testing.T) {
	root, dir, sp := hookruntest.Project(t)
	hookruntest.CoachOn(t, dir)
	env := hookrun.Env{Cwd: root, StateDir: dir, Spool: sp, Policy: hookruntest.Admitting(root), Project: hookruntest.ProjectID}
	if err := env.Append(spool.Event{Name: semconv.TermaSessionTitleEvent, SessionID: "s1"}); err != nil {
		t.Fatal(err)
	}
	for k := range hookruntest.Spooled(t, sp)[0].Attrs {
		if strings.HasPrefix(k, "terma.guide.") {
			t.Fatalf("undelivered session carries %s", k)
		}
	}
}

var directAppend = regexp.MustCompile(`\.Spool\.Append(Context|AsCollected)?\(`)

func TestHookRecordsReachTheSpoolOnlyThroughTheGuideStamp(t *testing.T) {
	root := filepath.Join("..", "..")
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		if filepath.Base(path) == "coach_delivery.go" {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if directAppend.Match(data) {
			t.Errorf("%s appends to the spool directly; use Env.Append so records carry the session's guide", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
