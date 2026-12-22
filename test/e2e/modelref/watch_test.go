package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type fakeSlack struct {
	posts []string
	err   error
}

func newWatcher(slack *fakeSlack) *watcher {
	return &watcher{patience: time.Minute, retry: time.Minute, state: &watchState{Sources: map[string]string{}, Models: map[string]KnownModel{}},
		now: func() time.Time { return time.Date(2026, 12, 21, 18, 30, 0, 0, time.UTC) }, log: io.Discard,
		save: func(*watchState) error { return nil },
		post: func(m *SlackMessage) error {
			if slack.err == nil {
				slack.posts = append(slack.posts, m.Text)
			}
			return slack.err
		}}
}

func (w *watcher) mustTake(t *testing.T, source string, r reading) {
	t.Helper()
	if err := w.take(source, r); err != nil {
		t.Fatal(err)
	}
}

func TestFirstSourceToNameAModelIsPostedOnce(t *testing.T) {
	slack := &fakeSlack{}
	w := newWatcher(slack)
	docs := func(ids ...string) reading { return reading{label: "Anthropic's docs", models: spottedIDs(ids)} }
	build := func(version string, ids ...string) reading {
		return reading{label: "Claude Code " + version, url: claudeCodeURL + version, version: version, models: spottedIDs(ids)}
	}
	w.mustTake(t, "anthropic-docs", docs("claude-opus-5-5"))
	w.mustTake(t, "claude-code", build("2.1.353", "claude-opus-5-5", "claude-ember-1"))
	if len(slack.posts) != 0 {
		t.Fatalf("a source's first read is what it knows, not news: %q", slack.posts)
	}
	w.mustTake(t, "claude-code", build("2.1.354", "claude-opus-5-5", "claude-opus-5-6", "claude-sonnet-5-6"))
	w.mustTake(t, "anthropic-docs", docs("claude-opus-5-5", "claude-opus-5-6", "claude-sonnet-5-6"))
	w.mustTake(t, "openrouter", reading{label: "openrouter", models: spottedIDs([]string{"claude-opus-5.6"})})
	w.mustTake(t, "anthropic-api", docs("claude-opus-5-6-20261221"))
	want := []string{"New models: Claude Opus 5.6, Claude Sonnet 5.6 (first seen in Claude Code 2.1.354)"}
	if !slices.Equal(slack.posts, want) {
		t.Errorf("posted %q, want %q", slack.posts, want)
	}
	if got := w.state.Models["claude-opus-5-6"]; got.Source != "claude-code" || !got.New {
		t.Errorf("remembered %+v", got)
	}
}

func TestOldModelsAreNoNews(t *testing.T) {
	slack := &fakeSlack{}
	w := newWatcher(slack)
	w.mustTake(t, "models.dev", reading{models: spottedIDs([]string{"claude-opus-5-5"})})
	w.mustTake(t, "models.dev", reading{models: []spotted{
		{id: "gemini-3-relic", released: "2026-01-02"}, {id: "ft:gpt-6:acme::1"},
		{id: "gemini-5-argon", name: "Gemini 5 Argon", released: "2026-12-20"}}})
	if want := []string{"New model: Gemini 5 Argon (first seen in )"}; !slices.Equal(slack.posts, want) {
		t.Errorf("posted %q, want %q", slack.posts, want)
	}
}

func TestAVersionSaysNothingAboutAge(t *testing.T) {
	known := []string{"claude-opus-5-6", "gpt-5.4-image-2", "qwen3.8-max-0902", "grok-4.20", "gemini-30-pro"}
	for _, id := range []string{"claude-opus-4-9", "gpt-image-3", "qwen3.8-max-0815", "grok-4.8", "gemini-6-pro"} {
		slack := &fakeSlack{}
		w := newWatcher(slack)
		w.mustTake(t, "x", reading{models: spottedIDs(known)})
		w.mustTake(t, "x", reading{models: spottedIDs([]string{id})})
		if len(slack.posts) != 1 {
			t.Errorf("%s: posted %q", id, slack.posts)
		}
	}
}

func TestASlackThatFailsIsAskedOnceARead(t *testing.T) {
	asked := 0
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
		asked++
		rw.WriteHeader(http.StatusBadGateway)
	}))
	defer srv.Close()
	if err := slackPoster(newClient(), srv.URL)(&SlackMessage{Text: "x"}); err == nil || asked != 1 {
		t.Errorf("asked %d times, %v", asked, err)
	}
}

func TestAWrongCatalogDateDoesNotSilenceTheVendor(t *testing.T) {
	slack := &fakeSlack{}
	w := newWatcher(slack)
	docs := func(ids ...string) reading { return reading{label: "xAI's docs", models: spottedIDs(ids)} }
	catalog := func(ids ...string) reading {
		r := reading{label: "models.dev"}
		for _, id := range ids {
			r.models = append(r.models, spotted{id: id, vendor: "xai", released: "2025-12-20"})
		}
		return r
	}
	w.mustTake(t, "xai-docs", docs("grok-4.20"))
	w.mustTake(t, "models.dev", catalog("grok-4.20", "grok-4"))
	w.mustTake(t, "models.dev", catalog("grok-4.20", "grok-4", "grok-5"))
	w.mustTake(t, "models.dev", catalog("grok-4.20", "grok-4", "grok-5"))
	if len(slack.posts) != 0 {
		t.Fatalf("a model the catalog dates a year back was news: %q", slack.posts)
	}
	w.mustTake(t, "xai-docs", docs("grok-4.20", "grok-4", "grok-5"))
	w.mustTake(t, "xai-docs", docs("grok-4.20", "grok-4", "grok-5"))
	w.mustTake(t, "models.dev", catalog("grok-4.20", "grok-4", "grok-5"))
	if want := []string{"New model: Grok 5 (first seen in xAI's docs)"}; !slices.Equal(slack.posts, want) {
		t.Errorf("posted %q, want %q", slack.posts, want)
	}
}

func TestAFileNamedAfterAModelIsNotOne(t *testing.T) {
	got := grokModels("`grok-4.8` [page](/developers/models/grok-4.8.md) ![x](/assets/grok-hero.png) grok-imagine-image-2.0.")
	if want := []string{"grok-4.8", "grok-imagine-image-2.0"}; !slices.Equal(got, want) {
		t.Errorf("read %q, want %q", got, want)
	}
}

func TestASourceThatStallsLaterIsReported(t *testing.T) {
	var log bytes.Buffer
	w := newWatcher(&fakeSlack{})
	w.log, w.patience = &log, 20*time.Millisecond
	var reads atomic.Int32
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	failed := w.run(ctx, []watched{{name: "claude-code", every: time.Millisecond, read: func(context.Context, string) (reading, error) {
		if reads.Add(1) == 2 {
			select {}
		}
		return reading{models: spottedIDs([]string{"claude-opus-5-6"})}, nil
	}}})
	if !slices.Equal(failed, []string{"claude-code"}) || !strings.Contains(log.String(), "::warning::claude-code: no answer in 20ms") {
		t.Errorf("failed %q, logged %q", failed, log.String())
	}
}

func TestSlackRefusingToTheEndFailsTheRun(t *testing.T) {
	for _, c := range []struct {
		patience time.Duration
		want     []string
	}{{20 * time.Millisecond, []string{"x"}}, {time.Minute, nil}} {
		w := newWatcher(&fakeSlack{err: errors.New("HTTP 404")})
		w.patience, w.retry = c.patience, time.Millisecond
		w.mustTake(t, "x", reading{models: spottedIDs([]string{"grok-4.20"})})
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		defer cancel()
		reads := 0
		failed := w.run(ctx, []watched{{name: "x", every: time.Millisecond, read: func(context.Context, string) (reading, error) {
			ids := []string{"grok-4.20", "grok-5"}
			if reads++; reads == 1 {
				ids = ids[:1]
			}
			return reading{models: spottedIDs(ids)}, nil
		}}})
		if !slices.Equal(failed, c.want) {
			t.Errorf("patience %s: failed %q, want %q", c.patience, failed, c.want)
		}
	}
}

func TestALateReadIsNotOverlapped(t *testing.T) {
	w := newWatcher(&fakeSlack{})
	w.patience = 5 * time.Millisecond
	var reads, running, most atomic.Int32
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	w.run(ctx, []watched{{name: "claude-code", every: time.Millisecond, read: func(context.Context, string) (reading, error) {
		most.Store(max(most.Load(), running.Add(1)))
		defer running.Add(-1)
		if reads.Add(1) == 4 {
			cancel()
		}
		time.Sleep(40 * time.Millisecond)
		return reading{models: spottedIDs([]string{"claude-opus-5-6"})}, nil
	}}})
	if reads.Load() != 4 || most.Load() != 1 {
		t.Errorf("%d reads, %d at once; want each after the one before it", reads.Load(), most.Load())
	}
}

func TestAFailedCatalogPostIsTriedSoon(t *testing.T) {
	slack := &fakeSlack{}
	w := newWatcher(slack)
	w.retry = time.Millisecond
	w.mustTake(t, "openrouter", reading{models: spottedIDs([]string{"grok-4.20"})})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	post, tries := w.post, 0
	w.post = func(m *SlackMessage) error {
		if tries++; tries == 1 {
			return errors.New("HTTP 502")
		}
		cancel()
		return post(m)
	}
	w.run(ctx, []watched{{name: "openrouter", every: time.Hour, read: func(context.Context, string) (reading, error) {
		return reading{label: "OpenRouter", models: spottedIDs([]string{"grok-4.20", "grok-5"})}, nil
	}}})
	if len(slack.posts) != 1 {
		t.Errorf("posted %q after %d tries", slack.posts, tries)
	}
}

func TestAFailedSaveIsTriedAgain(t *testing.T) {
	w := newWatcher(&fakeSlack{})
	saves, down := 0, true
	w.save = func(*watchState) error {
		if saves++; down {
			return errors.New("disk full")
		}
		return nil
	}
	r := reading{models: spottedIDs([]string{"grok-5"})}
	if err := w.take("x", r); err == nil {
		t.Fatal("a failed save passed")
	}
	down = false
	w.mustTake(t, "x", r)
	w.mustTake(t, "x", r)
	if saves != 2 {
		t.Errorf("saved %d times, want the failed save once more", saves)
	}
}

func TestSpellingsOfOneModelArePostedOnce(t *testing.T) {
	slack := &fakeSlack{}
	w := newWatcher(slack)
	w.mustTake(t, "x", reading{models: spottedIDs([]string{"gpt-6.3-astra"})})
	w.mustTake(t, "x", reading{models: spottedIDs([]string{"mistral-large-4", "mistral-large-4.0", "Mistral-Large-4-latest", "mistral-large-4-20261201"})})
	if want := []string{"New model: Mistral Large 4 (first seen in )"}; !slices.Equal(slack.posts, want) {
		t.Errorf("posted %q, want %q", slack.posts, want)
	}
}

func TestAVendorAddedLaterIsABaseline(t *testing.T) {
	slack := &fakeSlack{}
	w := newWatcher(slack)
	list := func(more ...spotted) reading {
		return reading{label: "OpenRouter", models: append([]spotted{{id: "gpt-6.3-astra", vendor: "openai"}}, more...)}
	}
	w.mustTake(t, "openrouter", list())
	w.mustTake(t, "openrouter", list(spotted{id: "qwen4-max", vendor: "alibaba"}, spotted{id: "qwen2.5-72b", vendor: "alibaba"}))
	if len(slack.posts) != 0 {
		t.Fatalf("a vendor's first read was news: %q", slack.posts)
	}
	w.mustTake(t, "openrouter", list(spotted{id: "qwen5-max", vendor: "alibaba"}))
	if len(slack.posts) != 1 {
		t.Errorf("posted %q, want the vendor's next model", slack.posts)
	}
}

func TestManyNewModelsAreOneShortPost(t *testing.T) {
	var many []spotted
	for i := range 200 {
		many = append(many, spotted{id: fmt.Sprintf("model%c%c-1", 'a'+i/26, 'a'+i%26)})
	}
	msg := newModels(many, reading{label: "OpenRouter"})
	if text := msg.Blocks[0].Text.Text; len(text) > 3000 || !strings.Contains(text, "and 190 more") {
		t.Errorf("%d characters: %q", len(text), text)
	}
}

func TestAFailedPostOrReadIsTriedAgain(t *testing.T) {
	slack := &fakeSlack{err: errors.New("down")}
	w := newWatcher(slack)
	w.mustTake(t, "openai-docs", reading{models: spottedIDs([]string{"gpt-6.3-astra"})})
	next := reading{label: "OpenAI's docs", models: spottedIDs([]string{"gpt-6.3-astra", "gpt-6.4-astra"})}
	if err := w.take("openai-docs", next); err == nil {
		t.Fatal("a post that failed passed")
	}
	if err := w.take("openai-docs", reading{}); err == nil {
		t.Error("an empty page read as no models")
	}
	slack.err = nil
	w.mustTake(t, "openai-docs", next)
	if want := []string{"New model: GPT-6.4 Astra (first seen in OpenAI's docs)"}; !slices.Equal(slack.posts, want) {
		t.Errorf("posted %q, want %q", slack.posts, want)
	}
}

func TestClaudeCodeIsScannedOnceAVersion(t *testing.T) {
	scans := 0
	newest := func() (string, error) { return "2.1.354", nil }
	models := func(string) ([]string, error) { scans++; return []string{"claude-opus-5-6"}, nil }
	r, err := claudeCode("2.1.353", newest, models)
	if err != nil || r.version != "2.1.354" || len(r.models) != 1 {
		t.Fatalf("read %+v, %v", r, err)
	}
	if r, err := claudeCode("2.1.354", newest, models); err != nil || scans != 1 || r.version != "2.1.354" {
		t.Errorf("scanned the same build %d times: %+v, %v", scans, r, err)
	}
}

func TestWatchRunsEachSourceOnItsOwn(t *testing.T) {
	slack := &fakeSlack{}
	w := newWatcher(slack)
	var log bytes.Buffer
	w.log = &log
	path := filepath.Join(t.TempDir(), "state.json")
	w.save = func(s *watchState) error { return writeJSON(path, s) }
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	reads := 0
	start := time.Now()
	dead := w.run(ctx, []watched{
		{name: "stalled", every: time.Hour, read: func(ctx context.Context, _ string) (reading, error) {
			time.Sleep(time.Minute)
			return reading{}, nil
		}},
		{name: "broken", every: time.Hour, read: func(context.Context, string) (reading, error) { return reading{}, errors.New("HTTP 500") }},
		{name: "build", every: time.Millisecond, read: func(_ context.Context, last string) (reading, error) {
			reads++
			switch reads {
			case 1:
				return reading{label: "Build 1", version: "1", models: spottedIDs([]string{"grok-4.7"})}, nil
			case 2:
				if last != "1" {
					t.Errorf("the build after 1 was read after %q", last)
				}
				return reading{label: "Build 2", version: "2", models: spottedIDs([]string{"grok-5"})}, nil
			}
			cancel()
			return reading{version: last}, nil
		}},
	})
	if want := []string{"New model: Grok 5 (first seen in Build 2)"}; !slices.Equal(slack.posts, want) {
		t.Errorf("posted %q, want %q", slack.posts, want)
	}
	if took := time.Since(start); took > 20*time.Second {
		t.Errorf("a stalled source held the run for %s", took)
	}
	if !slices.Equal(dead, []string{"stalled", "broken"}) {
		t.Errorf("never read: %q, want the stalled source and the broken one", dead)
	}
	if !strings.Contains(log.String(), "::warning::broken: HTTP 500") {
		t.Errorf("a broken source went unsaid: %q", log.String())
	}
	var saved watchState
	if err := readOptional(path, &saved); err != nil || saved.Sources["build"] != "2" || saved.Models["grok-5"].Source != "build" {
		t.Errorf("saved %+v, %v", saved, err)
	}
}

func TestVendorIndexesNameTheirModels(t *testing.T) {
	c, web := newFakeWeb(t, map[string]string{
		openAIDocsBase + "/api/docs/models.md": "[All](/api/docs/models/all.md) [GPT-6.4](/api/docs/models/gpt-6.4-astra.md)",
		googleDocsBase + "/models.md.txt":      "[Neon](/gemini-api/docs/models/x) [Gemini 5](/docs/models/gemini-5-argon)",
	})
	web.pages[xaiDocsBase+"/models.md"] = "| [grok-voice-4.0](/developers/models/grok-voice-4.0) | $1 |"
	for v, want := range map[*vendor]string{xAI: "grok-voice-4.0", openAI: "gpt-6.4-astra", google: "gemini-5-argon"} {
		if ids, err := v.index(t.Context(), c); err != nil || !slices.Contains(ids, want) {
			t.Errorf("%s's index: %q, %v", v.name, ids, err)
		}
	}
	if len(web.hits) != 3 {
		t.Errorf("an index is one request: %v", web.hits)
	}
}

func TestSourceOnGitNamesItsModels(t *testing.T) {
	raw := func(repo, file string) string {
		return "https://api.github.com/repos/" + repo + "/contents/" + file + "?ref=main"
	}
	pages := map[string]string{
		raw("openai/codex", "codex-rs/models-manager/models.json"):                `{"models": [{"slug": "gpt-6.4-astra", "base": "x"}]}`,
		raw("openai/openai-python", "src/openai/types/shared/chat_model.py"):      `ChatModel: TypeAlias = Literal["gpt-6.4-astra"]`,
		raw("openai/openai-python", "src/openai/types/shared/responses_model.py"): `ResponsesModel: TypeAlias = Union[str, ChatModel, Literal["gpt-6.4-astra-law"]]`,
		raw("anthropics/anthropic-sdk-python", "src/anthropic/types/model.py"):    "__all__ = [\"Model\"]\nLiteral[\n\"claude-opus-5-6\",]",
	}
	c, web := newFakeWeb(t, pages)
	got := map[string][]string{}
	read := func() (failed []string) {
		for _, src := range watchedSources(c, time.Minute) {
			if !strings.HasSuffix(src.name, "-git") {
				continue
			}
			r, err := src.read(t.Context(), "")
			if err != nil {
				failed = append(failed, src.name)
			}
			got[src.name] = nil
			for _, m := range r.models {
				got[src.name] = append(got[src.name], m.id)
			}
		}
		return failed
	}
	if failed := read(); len(failed) != 0 {
		t.Fatalf("not read: %v", failed)
	}
	for name, want := range map[string][]string{"codex-git": {"gpt-6.4-astra"}, "openai-sdk-git": {"gpt-6.4-astra", "gpt-6.4-astra-law"}, "anthropic-sdk-git": {"claude-opus-5-6"}} {
		if !slices.Equal(got[name], want) {
			t.Errorf("%s names %q, want %q", name, got[name], want)
		}
	}
	web.pages[raw("openai/openai-python", "src/openai/types/shared/responses_model.py")] = "moved"
	if failed := read(); !slices.Equal(failed, []string{"openai-sdk-git"}) {
		t.Errorf("a file without models passed: %v", failed)
	}
}
