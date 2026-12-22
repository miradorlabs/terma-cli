package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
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

func TestOnlyALowerMajorOfTheSameModelIsOlder(t *testing.T) {
	known := []string{"claude-opus-5-6", "gpt-5.4-image-2", "gpt-image-2", "gemini-4-live", "gemini-3.5-transcribe", "antigravity-preview-09-2026",
		"deep-research-preview-04-2026", "gemini-2.5-flash-native-audio-preview-12-2025", "qwen4-35b-a3b", "qwen3.8-max-0902", "gpt-6.3-astra", "o4-mini", "grok-4.20"}
	for id, older := range map[string]bool{
		"gpt-image-3": false, "gemini-live-2": false, "gemini-transcribe-2": false, "antigravity-preview-01-2027": false,
		"deep-research-preview-02-2027": false, "gemini-2.5-flash-native-audio-preview-03-2027": false, "qwen4-27b-a3b": false,
		"qwen3.8-max-0815": false, "claude-opus-6": false, "claude-ember-1": false, "gpt-6.3-astra-law": false, "gpt-7": false, "o5-mini": false,
		"grok-4.8": false, "claude-opus-5-5": false, "gpt-6.2-astra": false, "qwen3.7-max": false,
		"claude-opus-4-9": true, "gpt-image-1.5": true, "gpt-5.9-astra": true, "qwen2.5-max": true, "o3-mini": true, "grok-3": true,
	} {
		slack := &fakeSlack{}
		w := newWatcher(slack)
		w.mustTake(t, "x", reading{models: spottedIDs(known)})
		w.mustTake(t, "x", reading{models: spottedIDs([]string{id})})
		if posted := len(slack.posts) == 1; posted == older {
			t.Errorf("%s: posted %v, older %v", id, posted, older)
		}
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
