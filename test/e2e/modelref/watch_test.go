package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

type fakeSlack struct {
	posts []string
	err   error
}

func newWatcher(slack *fakeSlack) *watcher {
	return &watcher{state: &watchState{Sources: map[string]string{}, Models: map[string]KnownModel{}},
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
		{id: "claude-opus-4-9"}, {id: "gemini-3-relic", released: "2026-01-02"}, {id: "ft:gpt-6:acme::1"},
		{id: "gemini-5-argon", name: "Gemini 5 Argon", released: "2026-12-20"}}})
	if want := []string{"New model: Gemini 5 Argon (first seen in )"}; !slices.Equal(slack.posts, want) {
		t.Errorf("posted %q, want %q", slack.posts, want)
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
	w.run(ctx, []watched{
		{name: "slow", every: time.Hour, read: func(ctx context.Context, _ string) (reading, error) {
			<-ctx.Done()
			return reading{}, ctx.Err()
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
	for v, want := range map[*vendor]string{openAI: "gpt-6.4-astra", google: "gemini-5-argon"} {
		if ids, err := v.index(t.Context(), c); err != nil || !slices.Contains(ids, want) {
			t.Errorf("%s's index: %q, %v", v.name, ids, err)
		}
	}
	if len(web.hits) != 2 {
		t.Errorf("an index is one request: %v", web.hits)
	}
}

func TestSourceOnGitNamesItsModels(t *testing.T) {
	const raw = "https://raw.githubusercontent.com/"
	pages := map[string]string{
		raw + "openai/codex/main/codex-rs/models-manager/models.json":                `{"models": [{"slug": "gpt-6.4-astra", "base": "x"}]}`,
		raw + "openai/openai-python/main/src/openai/types/shared/chat_model.py":      `ChatModel: TypeAlias = Literal["gpt-6.4-astra"]`,
		raw + "openai/openai-python/main/src/openai/types/shared/responses_model.py": `ResponsesModel: TypeAlias = Union[str, ChatModel, Literal["gpt-6.4-astra-law"]]`,
		raw + "anthropics/anthropic-sdk-python/main/src/anthropic/types/model.py":    "__all__ = [\"Model\"]\nLiteral[\n\"claude-opus-5-6\",]",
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
	web.pages[raw+"openai/openai-python/main/src/openai/types/shared/responses_model.py"] = "moved"
	if failed := read(); !slices.Equal(failed, []string{"openai-sdk-git"}) {
		t.Errorf("a file without models passed: %v", failed)
	}
}
