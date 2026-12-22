package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/miradorlabs/terma-cli/e2e"
)

const (
	claudeCodeURL = "https://www.npmjs.com/package/@anthropic-ai/claude-code/v/"
	backfillAge   = 14 * 24 * time.Hour
	catalogEvery  = 10 * time.Minute
	maxNamed      = 10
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
	id, vendor, name, released string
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
	dirty bool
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
				text, _, err := c.do(ctx, http.MethodGet, "https://api.github.com/repos/"+g.repo+"/contents/"+f+"?ref=main", githubHeaders(), nil)
				if err != nil {
					return r, err
				}
				ids := g.models(string(text))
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
				return reading{label: v.name + "'s API", url: v.docsURL, models: observed(obs, false)}, err
			}})
		}
	}
	for _, cat := range catalogs {
		out = append(out, watched{name: cat.name, every: max(every, catalogEvery), read: func(ctx context.Context, _ string) (reading, error) {
			obs, err := cat.read(ctx, c)
			return reading{label: cat.label, url: cat.site, models: observed(obs, true)}, err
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

func githubHeaders() map[string]string {
	h := map[string]string{"Accept": "application/vnd.github.raw+json"}
	if token := os.Getenv("GITHUB_TOKEN"); token != "" {
		h["Authorization"] = "Bearer " + token
	}
	return h
}

func observed(obs []observation, catalog bool) []spotted {
	out := make([]spotted, len(obs))
	for i, o := range obs {
		out[i].id = o.id
		out[i].name, _ = o.facts[factName].(string)
		if catalog {
			out[i].vendor = o.vendor
			out[i].released, _ = o.facts[factReleasedAt].(string)
		}
	}
	return out
}

func (w *watcher) run(ctx context.Context, sources []watched) (never []string) {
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
				got, err := readUntil(ctx, src, version)
				if ctx.Err() != nil && err != nil {
					return
				}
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
	answered := map[string]bool{}
	for r := range results {
		err := r.err
		if err == nil {
			err = w.take(r.source, r.reading)
		}
		if err != nil && ctx.Err() == nil {
			fmt.Fprintf(w.log, "::warning::%s: %v\n", r.source, err)
		}
		answered[r.source] = answered[r.source] || err == nil
		r.done <- err == nil
	}
	for _, src := range sources {
		if !answered[src.name] {
			never = append(never, src.name)
		}
	}
	return never
}

func readUntil(ctx context.Context, src watched, version string) (reading, error) {
	type answer struct {
		reading
		err error
	}
	got := make(chan answer, 1)
	go func() {
		r, err := src.read(ctx, version)
		got <- answer{r, err}
	}()
	select {
	case a := <-got:
		return a.reading, a.err
	case <-ctx.Done():
		return reading{}, ctx.Err()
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
	bases := map[string]bool{source: true}
	var news []spotted
	for _, m := range r.models {
		base := source
		if m.vendor != "" {
			base += "/" + m.vendor
		}
		bases[base] = true
		_, read := w.state.Sources[base]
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
	w.dirty = w.dirty || len(first) > 0
	for base := range bases {
		if at, ok := w.state.Sources[base]; !ok || at != r.version {
			w.state.Sources[base] = r.version
			w.dirty = true
		}
	}
	if !w.dirty {
		return nil
	}
	for key, m := range first {
		w.state.Models[key] = m
	}
	if err := w.save(w.state); err != nil {
		return err
	}
	w.dirty = false
	return nil
}

func (w *watcher) backfilled(m spotted, now time.Time) bool {
	if at, err := time.Parse(time.DateOnly, m.released); err == nil && now.Sub(at) > backfillAge {
		return true
	}
	shape, major := versioned(m.id)
	for _, known := range w.state.Models {
		if other, newer := versioned(known.ID); other == shape && newer > major {
			return true
		}
	}
	return false
}

var (
	reWatchDate    = regexp.MustCompile(`-(?:\d{8}|\d{4}-\d{2}-\d{2}|\d{2}-\d{4}|\d{4})$`)
	reWatchSuffix  = regexp.MustCompile(`-(?:\d{8}|\d{4}-\d{2}-\d{2}|latest)$`)
	reVersionToken = regexp.MustCompile(`^([a-z]*)(\d+(?:\.\d+)*)$`)
)

func versioned(id string) (shape string, major int) {
	id = reWatchDate.ReplaceAllString(strings.TrimSuffix(strings.ToLower(id), "-latest"), "")
	var parts []string
	for _, t := range strings.Split(id, "-") {
		m := reVersionToken.FindStringSubmatch(t)
		if m == nil {
			parts = append(parts, t)
			continue
		}
		if len(parts) == 0 || m[1] != "" || !strings.HasSuffix(parts[len(parts)-1], "#") {
			parts = append(parts, m[1]+"#")
		}
		if major == 0 {
			first, _, _ := strings.Cut(m[2], ".")
			major, _ = strconv.Atoi(first)
		}
	}
	return strings.Join(parts, "-"), major
}

func watchKey(id string) string {
	key := norm(id)
	for {
		short := reWatchSuffix.ReplaceAllString(key, "")
		if short == key {
			return strings.TrimSuffix(key, "-0")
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
	shown := news[:min(len(news), maxNamed)]
	names := make([]string, len(shown))
	ids := make([]string, len(shown))
	for i, m := range shown {
		names[i] = modelName(m)
		ids[i] = "`" + slackEscape(m.id) + "`"
	}
	head := "New model: "
	if len(news) > 1 {
		head = "New models: "
	}
	head += strings.Join(names, ", ")
	if more := len(news) - len(shown); more > 0 {
		head += fmt.Sprintf(" and %d more", more)
	}
	return &SlackMessage{Text: head + " (first seen in " + r.label + ")", Blocks: []SlackBlock{{Type: "section", Text: &SlackText{Type: "mrkdwn",
		Text: fmt.Sprintf(":new: *%s*\nFirst seen in <%s|%s> · %s", slackEscape(head), r.url, slackEscape(r.label), strings.Join(ids, " "))}}}}
}
