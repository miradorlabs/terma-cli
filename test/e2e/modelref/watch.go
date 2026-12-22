package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/miradorlabs/terma-cli/e2e"
)

const (
	claudeCodeURL = "https://www.npmjs.com/package/@anthropic-ai/claude-code/v/"
	backfillAge   = 14 * 24 * time.Hour
	catalogEvery  = 10 * time.Minute
)

var reModelLiteral = regexp.MustCompile(`"([a-z0-9][a-z0-9.\-]*)"`)

var gitSources = []struct {
	name, label, repo string
	files             []string
	models            func(text string) []string
}{
	{"codex-git", "Codex's source", "openai/codex", []string{"codex-rs/models-manager/models.json"},
		func(text string) []string { return e2e.ModelsIn([]byte(text), "codex") }},
	{"openai-sdk-git", "OpenAI's SDK", "openai/openai-python",
		[]string{"src/openai/types/shared/chat_model.py", "src/openai/types/shared/responses_model.py"}, modelLiterals},
	{"anthropic-sdk-git", "Anthropic's SDK", "anthropics/anthropic-sdk-python", []string{"src/anthropic/types/model.py"}, modelLiterals},
}

func modelLiterals(text string) []string {
	var ids []string
	for _, m := range reModelLiteral.FindAllStringSubmatch(text, -1) {
		ids = append(ids, m[1])
	}
	return ids
}

type spotted struct {
	id, name, released string
}

type reading struct {
	label, url string
	version    string
	models     []spotted
}

type watched struct {
	name  string
	every time.Duration
	read  func(ctx context.Context, version string) (reading, error)
}

type watchState struct {
	SchemaVersion int                   `json:"schema_version"`
	Sources       map[string]string     `json:"sources"`
	Models        map[string]KnownModel `json:"models"`
}

type KnownModel struct {
	ID     string    `json:"id"`
	Source string    `json:"source"`
	At     time.Time `json:"at"`
	New    bool      `json:"new,omitempty"`
}

type watcher struct {
	state *watchState
	save  func(*watchState) error
	post  func(*SlackMessage) error
	now   func() time.Time
	log   io.Writer
}

func watchedSources(c *client, every time.Duration) []watched {
	out := []watched{
		{name: "claude-code", every: every, read: func(_ context.Context, version string) (reading, error) {
			return claudeCode(version, e2e.NewestClaude, e2e.ClaudeModels)
		}},
	}
	for _, g := range gitSources {
		out = append(out, watched{name: g.name, every: every, read: func(ctx context.Context, _ string) (reading, error) {
			r := reading{label: g.label, url: "https://github.com/" + g.repo + "/blob/main/" + g.files[0]}
			for _, f := range g.files {
				text, err := c.text(ctx, "https://raw.githubusercontent.com/"+g.repo+"/main/"+f)
				if err != nil {
					return r, err
				}
				ids := g.models(text)
				if len(ids) == 0 {
					return r, fmt.Errorf("%s: no models parsed", f)
				}
				r.models = append(r.models, spottedIDs(ids)...)
			}
			return r, nil
		}})
	}
	for _, v := range vendors {
		if v.index != nil {
			out = append(out, watched{name: v.id + "-docs", every: every, read: func(ctx context.Context, _ string) (reading, error) {
				ids, err := v.index(ctx, c)
				return reading{label: v.name + "'s docs", url: v.docsURL, models: spottedIDs(ids)}, err
			}})
		}
		if key := os.Getenv(v.keyEnv); v.keyEnv != "" && v.api != nil && key != "" {
			out = append(out, watched{name: v.id + "-api", every: every, read: func(ctx context.Context, _ string) (reading, error) {
				obs, err := v.api(ctx, c, key)
				return reading{label: v.name + "'s API", url: v.docsURL, models: observed(obs)}, err
			}})
		}
	}
	for _, cat := range catalogs {
		out = append(out, watched{name: cat.name, every: max(every, catalogEvery), read: func(ctx context.Context, _ string) (reading, error) {
			obs, err := cat.read(ctx, c)
			return reading{label: cat.label, url: cat.site, models: observed(obs)}, err
		}})
	}
	return out
}

func claudeCode(last string, newest func() (string, error), models func(version string) ([]string, error)) (reading, error) {
	version, err := newest()
	if err != nil || version == last {
		return reading{version: last}, err
	}
	ids, err := models(version)
	return reading{label: "Claude Code " + version, url: claudeCodeURL + version, version: version, models: spottedIDs(ids)}, err
}

func spottedIDs(ids []string) []spotted {
	out := make([]spotted, len(ids))
	for i, id := range ids {
		out[i] = spotted{id: id}
	}
	return out
}

func observed(obs []observation) []spotted {
	out := make([]spotted, len(obs))
	for i, o := range obs {
		out[i].id = o.id
		out[i].name, _ = o.facts[factName].(string)
		out[i].released, _ = o.facts[factReleasedAt].(string)
	}
	return out
}

func (w *watcher) run(ctx context.Context, sources []watched) {
	type result struct {
		source string
		reading
		err  error
		done chan bool
	}
	results := make(chan result)
	var wg sync.WaitGroup
	for _, src := range sources {
		version := w.state.Sources[src.name]
		wg.Go(func() {
			for ctx.Err() == nil {
				got, err := src.read(ctx, version)
				done := make(chan bool)
				results <- result{src.name, got, err, done}
				if <-done {
					version = got.version
				}
				if sleep(ctx, src.every) != nil {
					return
				}
			}
		})
	}
	go func() {
		wg.Wait()
		close(results)
	}()
	for r := range results {
		err := r.err
		if err == nil {
			err = w.take(r.source, r.reading)
		}
		if err != nil && ctx.Err() == nil {
			fmt.Fprintf(w.log, "::warning::%s: %v\n", r.source, err)
		}
		r.done <- err == nil
	}
}

func (w *watcher) take(source string, r reading) error {
	last, read := w.state.Sources[source]
	if read && r.version != "" && r.version == last {
		return nil
	}
	if len(r.models) == 0 {
		return fmt.Errorf("no models read")
	}
	now := w.now()
	first := map[string]KnownModel{}
	var news []spotted
	for _, m := range r.models {
		key := watchKey(m.id)
		_, known := w.state.Models[key]
		_, twice := first[key]
		if known || twice || !validID.MatchString(m.id) {
			continue
		}
		fresh := read && !w.backfilled(m, now)
		first[key] = KnownModel{ID: m.id, Source: source, At: now, New: fresh}
		if fresh {
			news = append(news, m)
		} else if read {
			fmt.Fprintf(w.log, "%s names %s: an older model, not posted\n", r.label, m.id)
		}
	}
	if len(news) > 0 {
		msg := newModels(news, r)
		if err := w.post(msg); err != nil {
			return err
		}
		fmt.Fprintln(w.log, msg.Text)
	}
	if read && len(first) == 0 && r.version == last {
		return nil
	}
	w.state.Sources[source] = r.version
	for key, m := range first {
		w.state.Models[key] = m
	}
	return w.save(w.state)
}

func (w *watcher) backfilled(m spotted, now time.Time) bool {
	if at, err := time.Parse(time.DateOnly, m.released); err == nil && now.Sub(at) > backfillAge {
		return true
	}
	key := watchKey(m.id)
	mine, line := version(key), family(key)
	if len(mine) == 0 {
		return false
	}
	for other := range w.state.Models {
		if family(other) == line && slices.Compare(version(other), mine) > 0 {
			return true
		}
	}
	return false
}

var reWatchSuffix = regexp.MustCompile(`-(?:\d{8}|\d{4}-\d{2}-\d{2}|latest)$`)

func watchKey(id string) string {
	key := norm(id)
	for {
		short := reWatchSuffix.ReplaceAllString(key, "")
		if short == key {
			return key
		}
		key = short
	}
}

func modelName(m spotted) string {
	if m.name != "" {
		return m.name
	}
	var words []string
	for _, t := range strings.Split(reWatchSuffix.ReplaceAllString(m.id, ""), "-") {
		n := len(words)
		switch {
		case t == "":
		case n > 0 && versionToken(t) && versionToken(words[n-1]):
			words[n-1] += "." + t
		case n > 0 && versionToken(t) && words[n-1] == "GPT":
			words[n-1] += "-" + t
		case t == "gpt" || t == "glm":
			words = append(words, strings.ToUpper(t))
		default:
			words = append(words, strings.ToUpper(t[:1])+t[1:])
		}
	}
	return strings.Join(words, " ")
}

func newModels(news []spotted, r reading) *SlackMessage {
	names := make([]string, len(news))
	ids := make([]string, len(news))
	for i, m := range news {
		names[i] = modelName(m)
		ids[i] = "`" + slackEscape(m.id) + "`"
	}
	head := "New model: "
	if len(news) > 1 {
		head = "New models: "
	}
	head += strings.Join(names, ", ")
	return &SlackMessage{Text: head + " (first seen in " + r.label + ")", Blocks: []SlackBlock{{Type: "section", Text: &SlackText{Type: "mrkdwn",
		Text: fmt.Sprintf(":new: *%s*\nFirst seen in <%s|%s> · %s", slackEscape(head), r.url, slackEscape(r.label), strings.Join(ids, " "))}}}}
}
