package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/miradorlabs/terma-cli/e2e/refdiff"
)

func testRun(now time.Time, obs ...observation) *run {
	r := &run{now: now, read: map[string]bool{}, failed: map[string]string{}, keyed: map[string]bool{"anthropic": true}}
	for _, o := range obs {
		r.read[o.source] = true
		r.obs = append(r.obs, o)
	}
	return r
}

func docsObs(id string, facts map[string]any) observation {
	return observation{source: "anthropic-docs", vendor: "anthropic", id: id, listed: true, facts: maps.Clone(facts),
		url: "https://platform.claude.com/docs/en/models/" + id, docs: map[string]Page{"overview": {Title: "Model page", Text: "# " + id + "\n"}}}
}

func catalogObs(id string, facts map[string]any) observation {
	return observation{source: "models.dev", vendor: "anthropic", id: id, url: "https://models.dev", facts: maps.Clone(facts)}
}

var (
	fable51 = map[string]any{factName: "Claude Fable 5.1", factReleasedAt: "2026-09-01", factContextWindow: int64(1_000_000),
		factMaxOutput: int64(128_000), factDefaultEffort: "high", factReasoningEfforts: []string{"low", "medium", "high"}}
	fable52 = map[string]any{factName: "Claude Fable 5.2", factReleasedAt: "2026-11-09", factContextWindow: int64(1_000_000),
		factMaxOutput: int64(128_000), factDefaultEffort: "medium", factLatency: "moderate", factReasoningEfforts: []string{"low", "medium", "high", "max"}}
)

func mustPublish(t *testing.T, dir string, r *run) *result {
	t.Helper()
	prev, err := readPublished(dir)
	if err != nil {
		t.Fatal(err)
	}
	res, err := publish(dir, r, prev, nil, map[string][]ChangelogEntry{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func tree(t *testing.T, dir string) map[string][]byte {
	t.Helper()
	files := map[string][]byte{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(p)
		files[strings.TrimPrefix(p, dir)] = data
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func readTimeline(t *testing.T, dir, id string) Timeline {
	t.Helper()
	var tl Timeline
	if err := readOptional(filepath.Join(dir, id, "timeline.json"), &tl); err != nil {
		t.Fatal(err)
	}
	return tl
}

func TestPublishIsStable(t *testing.T) {
	dir := t.TempDir()
	obs := []observation{docsObs("claude-fable-5-1", fable51), docsObs("claude-fable-5-2", fable52),
		catalogObs("claude-fable-5-2", map[string]any{factKnowledgeCutoff: "2026-06"})}
	mustPublish(t, dir, testRun(testNow, obs...))
	before := tree(t, dir)
	mustPublish(t, dir, testRun(testNow.Add(15*time.Minute), obs...))
	after := tree(t, dir)
	for name, data := range after {
		if !bytes.Equal(before[name], data) {
			t.Errorf("%s changed on a run that found nothing new:\n%s", name, data)
		}
	}
	if len(after) != len(before) {
		t.Errorf("%d files, then %d", len(before), len(after))
	}
}

func TestTimelineRecordsAChange(t *testing.T) {
	dir := t.TempDir()
	mustPublish(t, dir, testRun(testNow, docsObs("claude-fable-5-2", fable52)))
	lower := maps.Clone(fable52)
	lower[factMaxOutput] = int64(64_000)
	mustPublish(t, dir, testRun(testNow.Add(time.Hour), docsObs("claude-fable-5-2", lower)))
	tl := readTimeline(t, dir, "claude-fable-5-2")
	if len(tl.Steps) != 2 || tl.Steps[0].Event != "changed" || tl.Steps[1].Event != "listed" {
		t.Fatalf("steps = %+v", tl.Steps)
	}
	c := tl.Steps[0].Changes
	if len(c) != 1 || c[0].Title != "Max output: 128K → 64K" || c[0].Impact != "breaking" {
		t.Errorf("changes = %+v", c)
	}
	var recent Recent
	_ = readOptional(filepath.Join(dir, "recent.json"), &recent)
	if len(recent.Events) != 2 || recent.Events[0].Event != "changed" || !recent.GeneratedAt.Equal(testNow.Add(time.Hour)) {
		t.Errorf("recent = %+v", recent)
	}
}

func TestAnOutageIsNoChange(t *testing.T) {
	dir := t.TempDir()
	mustPublish(t, dir, testRun(testNow, docsObs("claude-fable-5-2", fable52),
		catalogObs("claude-fable-5-2", map[string]any{factKnowledgeCutoff: "2026-06", factOpenWeights: false})))
	r := testRun(testNow.Add(time.Hour))
	r.failed["anthropic-docs"], r.failed["models.dev"] = "503", "timeout"
	res := mustPublish(t, dir, r)
	s := res.snaps["claude-fable-5-2"]
	if s == nil || !s.Listed {
		t.Fatalf("model unlisted by an outage: %+v", s)
	}
	if s.Facts[factKnowledgeCutoff] != "2026-06" || s.Facts[factMaxOutput] != int64(128_000) {
		t.Errorf("facts lost in an outage: %v", s.Facts)
	}
	if tl := readTimeline(t, dir, "claude-fable-5-2"); len(tl.Steps) != 1 {
		t.Errorf("an outage made a step: %+v", tl.Steps[0])
	}
}

func TestUnlistedWhenTheVendorStopsListing(t *testing.T) {
	dir := t.TempDir()
	mustPublish(t, dir, testRun(testNow, docsObs("claude-fable-5-1", fable51), docsObs("claude-fable-5-2", fable52)))
	mustPublish(t, dir, testRun(testNow.Add(time.Hour), docsObs("claude-fable-5-2", fable52)))
	tl := readTimeline(t, dir, "claude-fable-5-1")
	if len(tl.Steps) != 2 || tl.Steps[0].Event != "unlisted" {
		t.Fatalf("steps = %+v", tl.Steps)
	}
	var idx Index
	_ = readOptional(filepath.Join(dir, "index.json"), &idx)
	for _, e := range idx.Models {
		if e.ID == "claude-fable-5-1" && (e.Status == nil || *e.Status != "unlisted") {
			t.Errorf("status = %v", e.Status)
		}
	}
}

func TestNotesCompareWhatBothState(t *testing.T) {
	dir := t.TempDir()
	res := mustPublish(t, dir, testRun(testNow, docsObs("claude-fable-5-1", fable51), docsObs("claude-fable-5-2", fable52)))
	n := res.notes["claude-fable-5-2"]
	if n.Predecessor == nil || *n.Predecessor != "claude-fable-5-1" {
		t.Fatalf("predecessor = %v", n.Predecessor)
	}
	var titles []string
	for _, c := range n.Changes {
		titles = append(titles, c.Title)
	}
	want := []string{"Default effort: high → medium", "Reasoning effort added: max"}
	if !slices.Equal(titles, want) {
		t.Errorf("changes = %q, want %q", titles, want)
	}
}

func TestAnnouncements(t *testing.T) {
	dir := t.TempDir()
	r := testRun(testNow, docsObs("claude-fable-5-1", fable51), docsObs("claude-fable-5-2", fable52))
	res := mustPublish(t, dir, r)
	var state probeState
	const site = "https://terma.ai"
	if a := announcements(res, site, "", &state); len(a) != 0 || len(state.Pending) != 0 {
		t.Errorf("a vendor's first publish announced %d models", len(a))
	}
	const id = "claude-fable-5-2"
	if a := announcements(res, site, "2026-11-01", &state); len(a) != 0 || !slices.Equal(state.Pending, []string{id}) {
		t.Fatalf("without checks %+v pending %v", a, state.Pending)
	}
	file := filepath.Join(dir, probeStateFile)
	if err := writeJSON(file, state); err != nil {
		t.Fatal(err)
	}
	state = probeState{}
	if err := readOptional(file, &state); err != nil {
		t.Fatal(err)
	}
	probed := func(r *run, overloaded bool) *result {
		t.Helper()
		prev, err := readPublished(dir)
		if err != nil {
			t.Fatal(err)
		}
		c := anthropicFixture(t, overloaded)
		res, err := publish(dir, r, prev, nil, nil, func(s *Snapshot) *Probes {
			return anthropicProbe(context.Background(), c, "k", s)
		})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	res = probed(r, true)
	if a := announcements(res, site, "", &state); len(a) != 0 || !slices.Equal(state.Pending, []string{id}) {
		t.Fatalf("a parameter went unanswered %+v pending %v", a, state.Pending)
	}
	res = probed(r, false)
	if a := announcements(res, site, "", &state); len(a) != 1 || a[0].Model != id || a[0].Rejected != 1 || a[0].Accepted == 0 || len(state.Pending) != 0 {
		t.Fatalf("recovered %+v pending %v", a, state.Pending)
	}
	if a := announcements(res, site, "", &state); len(a) != 0 {
		t.Errorf("duplicate %+v", a)
	}
	next := maps.Clone(fable52)
	next[factName], next[factReleasedAt] = "Claude Fable 5.3", "2026-12-01"
	long := docsObs("claude-fable-5-3", next)
	long.docs["whats_new"] = Page{Text: "## Breaking changes\n\n### " + strings.Repeat("A very long breaking change heading ", 6) +
		"\n\n### Thinking is always on\n\n### Forced tool use is refused\n"}
	res = probed(testRun(testNow.Add(time.Hour), docsObs("claude-fable-5-1", fable51), docsObs("claude-fable-5-2", fable52), long), false)
	a := announcements(res, site, "", &state)
	if len(a) != 1 || a[0].Model != "claude-fable-5-3" || a[0].URL != "https://terma.ai/m/claude-fable-5-3" {
		t.Fatalf("announcements = %+v", a)
	}
	text := a[0].Text
	if n := utf8.RuneCountInString(strings.TrimSuffix(text, a[0].URL)) + 23; n > 280 {
		t.Errorf("post is %d characters as X counts them:\n%s", n, text)
	}
	if !strings.HasPrefix(text, "Claude Fable 5.3 is out: 1M context, 128K output.\nNew since Claude Fable 5.2:") {
		t.Errorf("post:\n%s", text)
	}
	if got := slackEscape("Use <tool> & `computer_20251124`"); got != "Use &lt;tool&gt; &amp; `computer_20251124`" {
		t.Errorf("slackEscape = %q", got)
	}
	data, _ := json.Marshal(a[0].Slack)
	if !strings.Contains(string(data), `"View the notes"`) || !strings.Contains(string(data), "Thinking is always on") || !strings.Contains(string(data), "1 rejected") {
		t.Errorf("slack = %s", data)
	}
}

func TestFamilies(t *testing.T) {
	for id, want := range map[string]string{"claude-fable-5-2": "claude-fable", "claude-3-7-sonnet-20250219": "claude-sonnet",
		"gpt-6.1-sol": "gpt-sol", "gpt-5.5-pro": "gpt-pro", "gemini-3.5-flash-lite": "gemini-flash-lite",
		"gemini-3-flash-preview": "gemini-flash", "grok-4.20-0309-reasoning": "grok-reasoning", "grok-4.7": "grok"} {
		if got := family(id); got != want {
			t.Errorf("family(%s) = %s, want %s", id, got, want)
		}
	}
	snaps := map[string]*Snapshot{}
	for _, id := range []string{"claude-opus-4-1-20250805", "claude-opus-4-5-20251101", "claude-opus-4-6", "claude-opus-5", "claude-opus-5-5", "claude-mythos-preview"} {
		snaps[id] = &Snapshot{ID: id, Vendor: "anthropic", Family: family(id), Facts: map[string]any{}}
	}
	pred, succ := lineage(snaps)
	for id, want := range map[string]string{"claude-opus-4-5-20251101": "claude-opus-4-1-20250805", "claude-opus-4-6": "claude-opus-4-5-20251101",
		"claude-opus-5": "claude-opus-4-6", "claude-opus-5-5": "claude-opus-5"} {
		if pred[id] != want {
			t.Errorf("predecessor of %s = %q, want %s", id, pred[id], want)
		}
	}
	if _, ok := pred["claude-mythos-preview"]; ok || succ["claude-opus-5-5"] != "" {
		t.Errorf("pred %v succ %v", pred, succ)
	}
}

func TestDisagreements(t *testing.T) {
	for _, tc := range []struct {
		vals map[string]any
		want bool
	}{
		{map[string]any{"a": int64(1_000_000), "b": int64(1_048_576)}, false},
		{map[string]any{"a": int64(65_536), "b": int64(1_048_576)}, true},
		{map[string]any{"a": "2026-06", "b": "2026-06-30"}, false},
		{map[string]any{"a": "2026-04-20", "b": "2026-04-30"}, true},
		{map[string]any{"a": []string{"text"}, "b": []string{"text", "image"}}, false},
		{map[string]any{"a": true, "b": false}, true},
	} {
		if got := disagree(tc.vals); got != tc.want {
			t.Errorf("disagree(%v) = %v", tc.vals, got)
		}
	}
}

func TestTimelineIsPaged(t *testing.T) {
	dir := t.TempDir()
	tl := Timeline{SchemaVersion: schemaVersion, ID: "m"}
	for i := range 60 {
		tl.Steps = append([]Step{{At: testNow.Add(time.Duration(i) * time.Hour), Event: "changed", Changes: []refdiff.Change{}}}, tl.Steps...)
	}
	if err := writeTimelineFiles(dir, tl, 25); err != nil {
		t.Fatal(err)
	}
	first, _ := os.ReadFile(filepath.Join(dir, "timeline-1.json"))
	var head Timeline
	_ = readOptional(filepath.Join(dir, "timeline.json"), &head)
	if len(head.Steps) != 25 || len(head.Archives) != 2 || head.Archives[0].Steps != 25 || head.Archives[1].Steps != 10 {
		t.Fatalf("head %d steps, archives %+v", len(head.Steps), head.Archives)
	}
	tl.Steps = append([]Step{{At: testNow.Add(100 * time.Hour), Event: "changed", Changes: []refdiff.Change{}}}, tl.Steps...)
	if err := writeTimelineFiles(dir, tl, 25); err != nil {
		t.Fatal(err)
	}
	if again, _ := os.ReadFile(filepath.Join(dir, "timeline-1.json")); !bytes.Equal(first, again) {
		t.Error("a new step rewrote the oldest archive")
	}
	all, err := readTimelineFiles(dir)
	if err != nil || len(all.Steps) != 61 || !all.Steps[0].At.Equal(testNow.Add(100*time.Hour)) || !all.Steps[60].At.Equal(testNow) {
		t.Errorf("read back %d steps (%v)", len(all.Steps), err)
	}
}

func TestPageEditsStayOutOfTheFeed(t *testing.T) {
	dir := t.TempDir()
	mustPublish(t, dir, testRun(testNow, docsObs("claude-fable-5-2", fable52)))
	edited := docsObs("claude-fable-5-2", fable52)
	edited.docs["overview"] = Page{Title: "Model page", Text: "# claude-fable-5-2\n\nA new footer.\n"}
	mustPublish(t, dir, testRun(testNow.Add(time.Hour), edited))
	if tl := readTimeline(t, dir, "claude-fable-5-2"); len(tl.Steps) != 2 || tl.Steps[0].Changes[0].Category != "docs" {
		t.Fatalf("steps = %+v", tl.Steps)
	}
	var recent Recent
	_ = readOptional(filepath.Join(dir, "recent.json"), &recent)
	if len(recent.Events) != 1 || recent.Events[0].Event != "listed" {
		t.Errorf("feed = %+v", recent.Events)
	}
}

func TestUnlistedOnlyWhenEveryListSaysSo(t *testing.T) {
	dir := t.TempDir()
	api := observation{source: "anthropic-api", vendor: "anthropic", id: "claude-fable-5-1", listed: true, facts: map[string]any{}}
	mustPublish(t, dir, testRun(testNow, docsObs("claude-fable-5-1", fable51), api, docsObs("claude-fable-5-2", fable52)))
	r := testRun(testNow.Add(time.Hour), docsObs("claude-fable-5-2", fable52))
	r.failed["anthropic-api"] = "timeout"
	if res := mustPublish(t, dir, r); !res.snaps["claude-fable-5-1"].Listed {
		t.Fatal("unlisted while the API, which listed it, was not read")
	}
	r = testRun(testNow.Add(2*time.Hour), docsObs("claude-fable-5-2", fable52), observation{source: "anthropic-api", vendor: "anthropic", id: "claude-fable-5-2", listed: true, facts: map[string]any{}})
	if res := mustPublish(t, dir, r); res.snaps["claude-fable-5-1"].Listed {
		t.Error("still listed once every list was read without it")
	}
}

func TestAKeyRemovedIsNoOutage(t *testing.T) {
	dir := t.TempDir()
	api := observation{source: "anthropic-api", vendor: "anthropic", id: "claude-fable-5-1", listed: true, facts: map[string]any{}}
	mustPublish(t, dir, testRun(testNow, docsObs("claude-fable-5-1", fable51), api, docsObs("claude-fable-5-2", fable52)))
	r := testRun(testNow.Add(time.Hour), docsObs("claude-fable-5-2", fable52))
	r.keyed["anthropic"] = false
	if res := mustPublish(t, dir, r); res.snaps["claude-fable-5-1"].Listed {
		t.Error("still listed by an API whose key was taken away")
	}
}

func TestNotesKeepAChangelogNotRead(t *testing.T) {
	dir := t.TempDir()
	log := map[string][]ChangelogEntry{"anthropic": {{Date: "2026-11-09", URL: "u", Text: "* We launched Claude Fable 5.2."}}}
	run := func(at time.Time, logs map[string][]ChangelogEntry) []byte {
		t.Helper()
		prev, err := readPublished(dir)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := publish(dir, testRun(at, docsObs("claude-fable-5-2", fable52)), prev, nil, logs, nil); err != nil {
			t.Fatal(err)
		}
		data, _ := os.ReadFile(filepath.Join(dir, "claude-fable-5-2", "notes.json"))
		return data
	}
	first := run(testNow, log)
	if !strings.Contains(string(first), "We launched Claude Fable 5.2") {
		t.Fatalf("notes = %s", first)
	}
	if later := run(testNow.Add(time.Hour), map[string][]ChangelogEntry{}); !bytes.Equal(first, later) {
		t.Errorf("a changelog not read changed the notes:\n%s", later)
	}
}

func TestALinkedPageNotReadIsNoChange(t *testing.T) {
	const base = "https://developers.openai.com/api/docs"
	index := "# Models\n\n- [GPT-6.1 Sol](/api/docs/models/gpt-6.1-sol.md): x\n- [GPT-7](/api/docs/models/gpt-7.md): y\n"
	pages := map[string]string{base + "/models.md": index, base + "/models/gpt-6.1-sol.md": testdata(t, "openai/gpt-6.1-sol.md")}
	c, web := newFakeWeb(t, pages)
	dir := t.TempDir()
	run := func(at time.Time) *result {
		t.Helper()
		obs, err := openAIDocs(context.Background(), c, at)
		if err != nil {
			t.Fatal(err)
		}
		prev, err := readPublished(dir)
		if err != nil {
			t.Fatal(err)
		}
		r := testRun(at, obs...)
		r.read["openai-docs"] = true
		res, err := publish(dir, r, prev, nil, map[string][]ChangelogEntry{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	first := run(testNow)
	if first.snaps["gpt-6.1-sol"] == nil || first.snaps["gpt-7"] != nil {
		t.Fatalf("followed %v", sortedKeys(first.snaps))
	}
	before, _ := os.ReadFile(filepath.Join(dir, "gpt-6.1-sol", "snapshot.json"))
	web.mu.Lock()
	delete(web.pages, base+"/models/gpt-6.1-sol.md")
	web.mu.Unlock()
	second := run(testNow.Add(time.Hour))
	if s := second.snaps["gpt-6.1-sol"]; s == nil || !s.Listed {
		t.Fatal("a linked model whose page was not read was unlisted")
	}
	if after, _ := os.ReadFile(filepath.Join(dir, "gpt-6.1-sol", "snapshot.json")); !bytes.Equal(before, after) {
		t.Errorf("a page not read changed the snapshot:\n%s", after)
	}
	if tl := readTimeline(t, dir, "gpt-6.1-sol"); len(tl.Steps) != 1 {
		t.Errorf("a page not read made a step: %+v", tl.Steps[0])
	}
}

func TestOnlyAnsweredProbesAreObserved(t *testing.T) {
	calls := map[string]int{}
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		data, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(data, &body)
		model, _ := body["model"].(string)
		mu.Lock()
		calls[model]++
		mu.Unlock()
		switch {
		case model == "claude-fable-5-1":
			w.WriteHeader(529)
		case strings.HasSuffix(r.URL.Path, "/count_tokens"):
			_ = json.NewEncoder(w).Encode(map[string]any{"input_tokens": 3})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"model": model, "usage": map[string]any{"input_tokens": 1}})
		}
	}))
	t.Cleanup(srv.Close)
	c := newClient()
	c.wait, c.tries = time.Millisecond, 1
	c.rewrite = func(u string) string { return srv.URL + strings.TrimPrefix(u, "https://api.anthropic.com") }
	probe := func(s *Snapshot) *Probes { return anthropicProbe(context.Background(), c, "k", s) }
	prev, _ := readPublished(t.TempDir())
	res, err := publish(t.TempDir(), testRun(testNow, docsObs("claude-fable-5-1", fable51), docsObs("claude-fable-5-2", fable52)), prev, nil, nil, probe)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(res.observed, []string{"claude-fable-5-2"}) {
		t.Errorf("observed = %v", res.observed)
	}
	if calls["claude-fable-5-1"] != 1 {
		t.Errorf("a model whose plain request went unanswered was sent %d requests, want 1", calls["claude-fable-5-1"])
	}
	failing, answered := res.snaps["claude-fable-5-1"], res.snaps["claude-fable-5-2"]
	if !needsProbe(failing, "daily", time.Time{}, testNow.Add(15*time.Minute)) || needsProbe(answered, "daily", testNow, testNow.Add(15*time.Minute)) {
		t.Error("daily: want only the failing model due")
	}
}

func TestEveryModelOfAPageNotReadStays(t *testing.T) {
	dir := t.TempDir()
	page := "https://ai.google.dev/gemini-api/docs/models/gemini-9-flash"
	model := func(id string) observation {
		return observation{source: "google-docs", vendor: "google", id: id, url: page, listed: true,
			facts: map[string]any{factName: id, factContextWindow: int64(1_000_000)}, docs: map[string]Page{"overview": {Text: "# page\n"}}}
	}
	r := testRun(testNow, model("gemini-9-flash"), model("gemini-9-flash-preview"))
	mustPublish(t, dir, r)
	r = testRun(testNow.Add(time.Hour))
	r.read["google-docs"] = true
	r.obs = []observation{{source: "google-docs", vendor: "google", id: "gemini-9-flash", url: page, listed: true, stale: true}}
	res := mustPublish(t, dir, r)
	for _, id := range []string{"gemini-9-flash", "gemini-9-flash-preview"} {
		s := res.snaps[id]
		if s == nil || !s.Listed || s.Facts[factContextWindow] != int64(1_000_000) {
			t.Errorf("%s after its page was not read: %+v", id, s)
		}
		if tl := readTimeline(t, dir, id); len(tl.Steps) != 1 {
			t.Errorf("%s: a page not read made a step: %+v", id, tl.Steps[0])
		}
	}
}

func TestAModelOnlyAKeylessAPIListedIsUnlisted(t *testing.T) {
	dir := t.TempDir()
	api := observation{source: "anthropic-api", vendor: "anthropic", id: "claude-x-1", listed: true, facts: map[string]any{}}
	mustPublish(t, dir, testRun(testNow, api, docsObs("claude-fable-5-2", fable52)))
	r := testRun(testNow.Add(time.Hour), docsObs("claude-fable-5-2", fable52))
	r.keyed["anthropic"] = false
	if res := mustPublish(t, dir, r); res.snaps["claude-x-1"].Listed {
		t.Error("still listed by an API whose key was taken away, and by nothing else")
	}
}

func TestGeneratedAtFollowsEveryTimeline(t *testing.T) {
	dir := t.TempDir()
	mustPublish(t, dir, testRun(testNow, docsObs("claude-fable-5-2", fable52)))
	edited := docsObs("claude-fable-5-2", fable52)
	edited.docs["overview"] = Page{Title: "Model page", Text: "# claude-fable-5-2\n\nA new footer.\n"}
	mustPublish(t, dir, testRun(testNow.Add(time.Hour), edited))
	var idx Index
	_ = readOptional(filepath.Join(dir, "index.json"), &idx)
	if !idx.GeneratedAt.Equal(testNow.Add(time.Hour)) {
		t.Errorf("generated_at = %v, want the page edit's time", idx.GeneratedAt)
	}
}

func TestCatalogVendorLifecycle(t *testing.T) {
	dir := t.TempDir()
	k31MD := observation{
		source: "models.dev", vendor: "moonshot", id: "kimi-k3.1-pro", url: "https://models.dev", listed: true,
		facts: map[string]any{
			factName: "Kimi K3.1 Pro", factReleasedAt: "2026-10-23",
			factContextWindow: int64(262_144), factMaxOutput: int64(65_536),
		},
	}
	k31OR := observation{
		source: "openrouter", vendor: "moonshot", id: "kimi-k3-1-pro", url: "https://openrouter.ai/moonshotai/kimi-k3-1-pro", listed: true,
		facts: map[string]any{
			factName: "Kimi K3.1 Pro", factReasoning: true, factToolCalling: true,
		},
	}
	r1 := testRun(testNow, k31MD, k31OR)
	res1 := mustPublish(t, dir, r1)
	if len(res1.snaps) != 1 || res1.snaps["kimi-k3.1-pro"] == nil {
		t.Fatalf("expected single canonical snapshot kimi-k3.1-pro, got %v", res1.snaps)
	}
	if s := res1.snaps["kimi-k3.1-pro"]; !s.Listed || s.Facts[factReasoning] != true {
		t.Fatalf("merged snapshot = %+v", s)
	}
	var state probeState
	if a := announcements(res1, "https://terma.ai", "", &state); len(a) != 0 || len(state.Pending) != 0 {
		t.Fatalf("first publish announced %+v pending %v", a, state.Pending)
	}

	k32MD := observation{
		source: "models.dev", vendor: "moonshot", id: "kimi-k3.2", url: "https://models.dev", listed: true,
		facts: map[string]any{
			factName: "Kimi K3.2", factReleasedAt: "2026-12-20",
			factContextWindow: int64(524_288), factMaxOutput: int64(131_072),
		},
	}
	r2 := testRun(testNow.Add(time.Hour), k31MD, k31OR, k32MD)
	res2 := mustPublish(t, dir, r2)
	a := announcements(res2, "https://terma.ai", "", &state)
	if len(a) != 1 || a[0].Model != "kimi-k3.2" || len(state.Pending) != 0 {
		t.Fatalf("second publish announcements = %+v, pending = %v", a, state.Pending)
	}
	if data, _ := json.Marshal(a[0].Slack); strings.Contains(string(data), "API parameter checks") {
		t.Errorf("unprobed vendor slack message must omit probe checks: %s", data)
	}

	rOutage := &run{
		now:    testNow.Add(2 * time.Hour),
		read:   map[string]bool{"openrouter": true},
		failed: map[string]string{"models.dev": "503"},
		keyed:  map[string]bool{},
		obs:    []observation{k31OR},
	}
	resOutage := mustPublish(t, dir, rOutage)
	if !resOutage.snaps["kimi-k3.2"].Listed {
		t.Error("models.dev outage must not unlist kimi-k3.2")
	}

	rDropped := &run{
		now:    testNow.Add(3 * time.Hour),
		read:   map[string]bool{"models.dev": true, "openrouter": true},
		failed: map[string]string{},
		keyed:  map[string]bool{},
		obs:    []observation{k31MD, k31OR},
	}
	resDropped := mustPublish(t, dir, rDropped)
	if resDropped.snaps["kimi-k3.2"].Listed {
		t.Error("kimi-k3.2 removed from both catalogs must be unlisted")
	}
}

func TestCatalogVendorDriftAndWantedFilter(t *testing.T) {
	dir := t.TempDir()
	k31MD := observation{
		source: "models.dev", vendor: "moonshot", id: "kimi-k3.1-pro", url: "https://models.dev", listed: true,
		facts: map[string]any{factName: "Kimi K3.1 Pro", factContextWindow: int64(262_144)},
	}
	m5MD := observation{
		source: "models.dev", vendor: "mistral", id: "mistral-5-flash", url: "https://models.dev", listed: true,
		facts: map[string]any{factName: "Mistral 5 Flash", factContextWindow: int64(1_048_576)},
	}
	mustPublish(t, dir, testRun(testNow, k31MD, m5MD))

	rDrift := &run{
		now:    testNow.Add(time.Hour),
		read:   map[string]bool{"models.dev": true},
		failed: map[string]string{},
		keyed:  map[string]bool{},
		obs:    []observation{m5MD},
	}
	resDrift := mustPublish(t, dir, rDrift)
	if s := resDrift.snaps["kimi-k3.1-pro"]; s == nil || !s.Listed || s.Facts[factContextWindow] != int64(262_144) {
		t.Fatalf("missing vendor bucket in models.dev must not unlist or drop facts: %+v", s)
	}

	rFiltered := &run{
		now:    testNow.Add(2 * time.Hour),
		read:   map[string]bool{"anthropic-docs": true, "models.dev": true},
		wanted: map[string]bool{"anthropic": true},
		failed: map[string]string{},
		keyed:  map[string]bool{},
		obs: []observation{
			docsObs("claude-fable-5-2", fable52),
			{source: "models.dev", vendor: "deepseek", id: "deepseek-v4", url: "https://models.dev", listed: true, facts: map[string]any{factName: "DeepSeek V4"}},
		},
	}
	resFiltered := mustPublish(t, dir, rFiltered)
	if resFiltered.snaps["deepseek-v4"] != nil {
		t.Error("unrequested catalog vendor must not be added during a filtered run")
	}
	if resFiltered.snaps["kimi-k3.1-pro"] == nil || !resFiltered.snaps["kimi-k3.1-pro"].Listed {
		t.Error("existing catalog vendor must remain listed during a filtered run")
	}

	collision := followed(&run{
		now:  testNow,
		read: map[string]bool{"anthropic-docs": true, "openrouter": true},
		obs: []observation{
			{source: "openrouter", vendor: "mistral", id: "shared-id", listed: true},
			{source: "anthropic-docs", vendor: "anthropic", id: "shared-id", listed: true},
		},
	}, map[string]*Snapshot{})
	if collision["shared-id"].vendor != "anthropic" {
		t.Errorf("higher-ranked source must win ID collision, got %+v", collision["shared-id"])
	}
}
