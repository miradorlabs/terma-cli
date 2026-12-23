package main

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"
)

var testNow = time.Date(2026, 11, 10, 6, 45, 0, 0, time.UTC)

func byID(obs []observation) map[string]observation {
	m := map[string]observation{}
	for _, o := range obs {
		m[o.id] = o
	}
	return m
}

func wantFacts(t *testing.T, id string, f map[string]any, want map[string]any) {
	t.Helper()
	for k, v := range want {
		if !reflect.DeepEqual(f[k], v) {
			t.Errorf("%s: %s = %#v, want %#v", id, k, f[k], v)
		}
	}
}

func TestAnthropicDocs(t *testing.T) {
	const base = "https://platform.claude.com/docs/en"
	c, _ := newFakeWeb(t, map[string]string{
		base + "/about-claude/model-deprecations.md":      testdata(t, "anthropic/model-deprecations.md"),
		base + "/about-claude/models/overview.md":         testdata(t, "anthropic/overview.md"),
		base + "/models/fable-5-2/overview.md":            testdata(t, "anthropic/fable-5-2.md"),
		base + "/models/fable-5-2/whats-new-fable-5-2.md": testdata(t, "anthropic/whats-new-fable-5-2.md"),
	})
	obs, err := anthropicDocs(context.Background(), c, testNow)
	if err != nil {
		t.Fatal(err)
	}
	m := byID(obs)
	fable, ok := m["claude-fable-5-2"]
	if !ok || !fable.listed {
		t.Fatalf("claude-fable-5-2 not listed: %v", m)
	}
	wantFacts(t, "claude-fable-5-2", fable.facts, map[string]any{
		factName: "Claude Fable 5.2", factStatus: "active", factRetiresNotBefore: "2027-11-09", factReleasedAt: "2026-11-09",
		factContextWindow: int64(1_000_000), factMaxOutput: int64(128_000), factDefaultEffort: "high",
		factKnowledgeCutoff: "2026-06", factThinking: "adaptive (always on)", factReasoning: true, factLatency: "moderate",
		factAliases: []string{"claude-fable-5-2"},
	})
	if ids, _ := fable.facts[factPlatformIDs].(map[string]string); ids["Amazon Bedrock"] != "anthropic.claude-fable-5-2" {
		t.Errorf("platform ids = %v", fable.facts[factPlatformIDs])
	}
	if fable.docs["overview"].URL != base+"/models/fable-5-2/overview" || fable.docs["whats_new"].Text == "" {
		t.Errorf("docs = %v", fable.docs)
	}
	sonnet := m["claude-sonnet-4-5-20250929"]
	wantFacts(t, "claude-sonnet-4-5-20250929", sonnet.facts, map[string]any{
		factStatus: "deprecated", factDeprecatedAt: "2026-09-30", factRetiresAt: "2026-11-30"})
	if _, ok := sonnet.facts[factRetiresNotBefore]; ok {
		t.Error("a retirement date is not a no-sooner-than")
	}
}

func TestAnthropicDocsWithoutStatusTableFails(t *testing.T) {
	c, _ := newFakeWeb(t, map[string]string{
		"https://platform.claude.com/docs/en/about-claude/model-deprecations.md": "# Model deprecations\n\nNothing here.\n",
	})
	if _, err := anthropicDocs(context.Background(), c, testNow); err == nil {
		t.Fatal("no error for a status page without its table")
	}
}

func TestOpenAIDocs(t *testing.T) {
	const base = "https://developers.openai.com/api/docs"
	c, _ := newFakeWeb(t, map[string]string{
		base + "/models.md": "# Models\n\n- [GPT-6.1 Sol](/api/docs/models/gpt-6.1-sol.md): Near-Astra.\n" +
			"- [GPT-Audio-1.5](/api/docs/models/gpt-audio-1.5.md): Voice.\n- [all models](/api/docs/models/all.md)\n",
		base + "/models/gpt-6.1-sol.md": testdata(t, "openai/gpt-6.1-sol.md"),
		base + "/deprecations.md":       testdata(t, "openai/deprecations.md"),
		base + "/models/gpt-audio-1.5.md": "# GPT-Audio-1.5\n\nModel ID: `gpt-audio-1.5`\n\n## Model details\n\n- Input modalities: text, audio\n" +
			"- Output modalities: text, audio\n\n## Endpoints\n\n| Endpoint | Route | Support |\n| --- | --- | --- |\n| Chat Completions | `v1/chat/completions` | Supported |\n",
	})
	obs, err := openAIDocs(context.Background(), c, testNow)
	if err != nil {
		t.Fatal(err)
	}
	m := byID(obs)
	if _, ok := m["gpt-audio-1.5"]; ok {
		t.Error("a voice model is followed")
	}
	sol, ok := m["gpt-6.1-sol"]
	if !ok {
		t.Fatalf("gpt-6.1-sol not followed: %v", m)
	}
	wantFacts(t, "gpt-6.1-sol", sol.facts, map[string]any{
		factName: "GPT-6.1 Sol", factContextWindow: int64(1_050_000), factMaxInput: int64(922_000), factMaxOutput: int64(128_000),
		factKnowledgeCutoff: "2026-04-30", factReasoning: true, factDefaultEffort: "medium",
		factReasoningEfforts: []string{"low", "medium", "high", "xhigh", "max"},
		factInputModalities:  []string{"text", "image"}, factOutputModalities: []string{"text"},
		factEndpoints: []string{"v1/chat/completions", "v1/responses", "v1/batch"}, factToolCalling: true, factStructuredOutputs: true,
	})
	if ids, _ := sol.facts[factPlatformIDs].(map[string]string); ids["Amazon Bedrock"] != "openai.gpt-6.1-sol" || ids["Google Cloud"] != "gpt-6.1-sol" {
		t.Errorf("platform ids = %v", sol.facts[factPlatformIDs])
	}
}

func TestGoogleDocs(t *testing.T) {
	const base = "https://ai.google.dev/gemini-api/docs"
	c, _ := newFakeWeb(t, map[string]string{
		base + "/models.md.txt":                   `# Models` + "\n\n" + `{% card href="/docs/models/gemini-4-argon" /%}` + "\n",
		base + "/models/gemini-4-argon.md.txt":    testdata(t, "google/gemini-4-argon.md.txt"),
		base + "/whats-new-gemini-4-argon.md.txt": testdata(t, "google/whats-new-gemini-4-argon.md.txt"),
	})
	obs, err := googleDocs(context.Background(), c, testNow)
	if err != nil {
		t.Fatal(err)
	}
	argon, ok := byID(obs)["gemini-4-argon"]
	if !ok {
		t.Fatalf("gemini-4-argon not followed: %v", obs)
	}
	wantFacts(t, "gemini-4-argon", argon.facts, map[string]any{
		factName: "Gemini 4 Argon", factContextWindow: int64(1_048_576), factMaxOutput: int64(65_536),
		factInputModalities: []string{"text", "image", "video", "audio", "pdf"}, factOutputModalities: []string{"text"},
		factReasoning: true, factToolCalling: true, factStructuredOutputs: true,
	})
	if _, ok := argon.facts[factReleasedAt]; ok {
		t.Error(`a page's "latest update" is no release date`)
	}
	if argon.docs["whats_new"].Text == "" {
		t.Error("no what's new page")
	}
}

func TestXAIDocs(t *testing.T) {
	const base = "https://docs.x.ai/developers"
	c, _ := newFakeWeb(t, map[string]string{
		base + "/models.md": "# Models\n\n### Text API Pricing\n\n| Model | Context |\n| --- | --- |\n" +
			"| grok-4.7 (< 200k prompt tokens) | 500k |\n| grok-4.7 (≥ 200k prompt tokens) | 500k |\n| grok-build-0.1 (< 200k prompt tokens) | 256k |\n\n### Imagine Pricing\n",
		base + "/models/grok-4.7.md": testdata(t, "xai/grok-4.7.md"),
	})
	obs, err := xaiDocs(context.Background(), c, testNow)
	if err != nil {
		t.Fatal(err)
	}
	m := byID(obs)
	if len(m) != 2 {
		t.Fatalf("followed %d models, want grok-4.7 and grok-build-0.1 (one without a page): %v", len(m), m)
	}
	wantFacts(t, "grok-4.7", m["grok-4.7"].facts, map[string]any{
		factName: "Grok 4.7", factContextWindow: int64(500_000), factBatch: true, factToolCalling: true, factReasoning: true,
		factReasoningEfforts: []string{"low", "medium", "high", "xhigh"}, factDefaultEffort: "high",
		factInputModalities: []string{"text", "image"}, factOutputModalities: []string{"text"},
		factRegions: []string{"us-east-1", "us-west-2", "us-central-1"},
	})
}

func TestChangelogs(t *testing.T) {
	for _, tc := range []struct {
		v           *vendor
		file        string
		first, last string
		id, name    string
		mentions    int
	}{
		{anthropic, "anthropic/release-notes.md", "2026-11-09", "2026-10-30", "claude-fable-5-2", "Claude Fable 5.2", 7},
		{openAI, "openai/changelog.md", "2026-11-05", "2026-10-30", "gpt-6.1-sol", "GPT-6.1 Sol", -1},
		{google, "google/changelog.md.txt", "2026-11-06", "", "gemini-4-argon", "Gemini 4 Argon", -1},
		{xAI, "xai/release-notes.md", "2026-11", "2026-09", "grok-4.7", "Grok 4.7", 1},
	} {
		entries := splitChangelog(testdata(t, tc.file), tc.v, testNow)
		if len(entries) == 0 {
			t.Errorf("%s: no entries", tc.v.id)
			continue
		}
		if entries[0].Date != tc.first {
			t.Errorf("%s: first date %s, want %s", tc.v.id, entries[0].Date, tc.first)
		}
		if tc.last != "" && entries[len(entries)-1].Date != tc.last {
			t.Errorf("%s: last date %s, want %s", tc.v.id, entries[len(entries)-1].Date, tc.last)
		}
		if n := len(mentions(entries, tc.id, tc.name)); tc.mentions >= 0 && n != tc.mentions {
			t.Errorf("%s: %d entries name %s, want %d", tc.v.id, n, tc.id, tc.mentions)
		}
	}
}

func TestXAIYearsRollBack(t *testing.T) {
	text := "## February\n\n### A\n\nOne.\n\n## January\n\n### B\n\nTwo.\n\n## December\n\n### C\n\nThree.\n"
	got := splitChangelog(text, xAI, time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC))
	var dates []string
	for _, e := range got {
		dates = append(dates, e.Date)
	}
	want := []string{"2026-02", "2026-01", "2025-12"}
	if !reflect.DeepEqual(dates, want) {
		t.Errorf("dates = %v, want %v", dates, want)
	}
}

func TestNamesAreWhole(t *testing.T) {
	for _, tc := range []struct {
		text string
		want bool
	}{
		{"We launched Claude Fable 5 today.", true},
		{"We launched Claude Fable 5.1 today.", false},
		{"Claude Fable 5, Claude Opus 5", true},
		{"use `claude-fable-5-1`", false},
		{"use `claude-fable-5`.", true},
	} {
		if got := names(tc.text, "claude-fable-5", "Claude Fable 5"); got != tc.want {
			t.Errorf("names(%q) = %v, want %v", tc.text, got, tc.want)
		}
	}
}

func TestVendorHighlights(t *testing.T) {
	ant := Page{Text: testdata(t, "anthropic/whats-new-fable-5-2.md")}
	got := vendorHighlights(&ant, nil, 5)
	if len(got) != 4 || got[0] != "Editing earlier turns invalidates thinking blocks on every account" {
		t.Errorf("Anthropic: %q", got)
	}
	gem := Page{Text: testdata(t, "google/whats-new-gemini-4-argon.md.txt")}
	got = vendorHighlights(&gem, nil, 5)
	if len(got) == 0 || got[0] != "Unified 1M input-output token limit" {
		t.Errorf("Google: %q", got)
	}
	got = vendorHighlights(nil, []ChangelogEntry{
		{Text: "Feature · Model: gpt-6.1-sol · API: v1/responses\n\nReleased [GPT-6.1 Sol](/x) for complex work. More text."},
		{Text: "### Grok 4.7\n\nGrok 4.7 is now available on the xAI API. It has a 500k context."},
	}, 5)
	want := []string{"Released GPT-6.1 Sol for complex work.", "Grok 4.7 is now available on the xAI API."}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("changelog highlights = %q, want %q", got, want)
	}
}

func TestParsers(t *testing.T) {
	for in, want := range map[string]int64{"1M": 1_000_000, "128K tokens": 128_000, "500k": 500_000, "1,050,000 context window": 1_050_000, "65,536": 65_536} {
		if got, ok := tokenCount(in); !ok || got != want {
			t.Errorf("tokenCount(%q) = %d, %v; want %d", in, got, ok, want)
		}
	}
	for in, want := range map[string]string{"November 9, 2026": "2026-11-09", "Nov 5, 2026": "2026-11-05", "Jun 2026": "2026-06",
		"Apr 30, 2026 knowledge cutoff": "2026-04-30", "2026-06": "2026-06", "2026-11-09T18:30:00Z": "2026-11-09", "Not sooner than November 9, 2027": "2027-11-09", "N/A": ""} {
		if got := isoDate(in); got != want {
			t.Errorf("isoDate(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestLifecycles(t *testing.T) {
	now := testNow
	m := map[string]map[string]any{}
	for _, o := range openAIDeprecations(testdata(t, "openai/deprecations.md"), "u", now) {
		m[o.id] = o.facts
	}
	wantFacts(t, "gpt-image-2-2026-04-21", m["gpt-image-2-2026-04-21"], map[string]any{
		factRetiresAt: "2027-02-10", factStatus: "deprecated", factDeprecatedAt: "2026-11-10",
		factReplacement: "gpt-image-2.6-sunburst or gpt-image-2.6-flare"})
	wantFacts(t, "gpt-4o-2024-11-20", m["gpt-4o-2024-11-20"], map[string]any{factRetiresAt: "2027-01-14", factReplacement: "gpt-6-luna"})
	if f := m["gpt-4o-2024-11-20"]; lifecycle(f[factRetiresAt].(string), time.Date(2027, 2, 1, 0, 0, 0, 0, time.UTC)) != "retired" {
		t.Error("a model past its shutdown is not retired")
	}
	m = map[string]map[string]any{}
	for _, o := range googleDeprecations(testdata(t, "google/deprecations.md.txt"), "u", now) {
		m[o.id] = o.facts
	}
	wantFacts(t, "gemini-3-flash-preview", m["gemini-3-flash-preview"], map[string]any{
		factStatus: "preview", factReleasedAt: "2025-12-17", factReplacement: "gemini-3.6-flash"})
	wantFacts(t, "gemini-3-pro-preview", m["gemini-3-pro-preview"], map[string]any{
		factStatus: "retired", factRetiresAt: "2026-03-09", factReplacement: "gemini-3.1-pro-preview"})
	if f := m["gemini-3.8-live"]; f[factStatus] != "active" || f[factRetiresAt] != nil {
		t.Errorf("gemini-3.8-live = %v (no shutdown date announced)", f)
	}
}

func TestGoogleDocsHTML(t *testing.T) {
	const base = "https://ai.google.dev/gemini-api/docs"
	const page = `# Gemini Helium {#gemini-helium}

Gemini Helium is Google's frontier reasoning model.

## Pricing {#pricing}

<table>
<thead><tr><th>Feature</th><th>Paid Tier</th></tr></thead>
<tbody><tr><td>Input</td><td>$2.00</td></tr></tbody>
</table>

## Model details {#model-details}

<table>
<thead>
<tr><th>Property</th><th>Description</th></tr>
</thead>
<tbody>
<tr><th>Model code</th><th>` + "`gemini-helium`" + `</th></tr>
<tr>
<td>Supported data types</td>
<td>

**Inputs**
Text, image, video, audio, and PDF

**Output**
Text

</td>
</tr>
<tr>
<td>Token limits</td>
<td>

**Context window**
1,048,576

**Max output**
65,536

</td>
</tr>
<tr>
<td>Capabilities</td>
<td>

[**Function calling**](/gemini-api/docs/function-calling)

supported

[**Structured outputs**](/gemini-api/docs/structured-outputs)

supported

[**Thinking**](/gemini-api/docs/thinking)

Supported (minimal, low, medium, high, xhigh)

Note: ` + "`minimal`" + ` is not supported with search.

[**Context caching**](/gemini-api/docs/caching)

Supported (Implicit only)

Note: Explicit caching is not supported.

**[Search grounding](/gemini-api/docs/grounding)**

&nbsp;supported

**Note:**

Supported only in paid tier.

[**Live API**](/gemini-api/docs/live-api)

not-supported

</td>
</tr>
<tr><td>Knowledge cutoff</td><td>November 2026</td></tr>
<tr><td>Versions</td><td>` + "`gemini-helium`" + `</td></tr>
</tbody>
</table>

Read [What's new in Gemini Helium](/docs/whats-new-gemini-helium).
`
	const whatsNew = `# What's new in Gemini Helium {#whats-new}

## What's new {#whats-new}

### Adaptive reasoning {#adaptive-reasoning}

Faster reasoning on hard tasks.
`
	const deprecations = `# Deprecations {#deprecations}

## Gemini models {#gemini-models}

<table>
<thead>
<tr><th>Model</th><th>Release date</th><th>Shutdown date</th><th>Recommended replacement</th></tr>
</thead>
<tbody>
<tr><th>` + "`gemini-helium`" + `</th><th>December 18, 2026</th><th>-</th><th>-</th></tr>
</tbody>
</table>

### Preview models {#preview-models}

<table>
<thead>
<tr><th>Model</th><th>Release date</th><th>Shutdown date</th><th>Recommended replacement</th></tr>
</thead>
<tbody>
<tr><td>` + "`gemini-4-neon`" + `</td><td>November 18, 2026</td><td>-</td><td>` + "`gemini-helium`" + `</td></tr>
</tbody>
</table>

### Deprecated models {#deprecated-models}

<table>
<thead>
<tr><th>Model</th><th>Release date</th><th>Shutdown date</th><th>Recommended replacement</th></tr>
</thead>
<tbody>
<tr><td>` + "`gemini-3-pro-preview`" + `</td><td>November 18, 2025</td><td>March 9, 2026</td><td>` + "`gemini-helium`" + `</td></tr>
</tbody>
</table>
`
	c, _ := newFakeWeb(t, map[string]string{
		base + "/models.md.txt":                  "# Models\n\n- [Gemini Helium](/docs/models/gemini-helium)\n",
		base + "/models/gemini-helium.md.txt":    page,
		base + "/whats-new-gemini-helium.md.txt": whatsNew,
		base + "/deprecations.md.txt":            deprecations,
	})
	obs, err := googleDocs(context.Background(), c, time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	var heliumPage, heliumDep observation
	var neonDep, proDep observation
	for _, o := range obs {
		switch {
		case o.id == "gemini-helium" && o.listed:
			heliumPage = o
		case o.id == "gemini-helium" && !o.listed:
			heliumDep = o
		case o.id == "gemini-4-neon":
			neonDep = o
		case o.id == "gemini-3-pro-preview":
			proDep = o
		}
	}
	if heliumPage.id == "" {
		t.Fatalf("gemini-helium page observation missing: %v", obs)
	}
	wantFacts(t, "gemini-helium", heliumPage.facts, map[string]any{
		factName:              "Gemini Helium",
		factDescription:       "Gemini Helium is Google's frontier reasoning model.",
		factContextWindow:     int64(1_048_576),
		factMaxOutput:         int64(65_536),
		factInputModalities:   []string{"text", "image", "video", "audio", "pdf"},
		factOutputModalities:  []string{"text"},
		factFeatures:          []string{"function calling", "structured outputs", "thinking", "context caching", "search grounding"},
		factUnsupported:       []string{"live api"},
		factToolCalling:       true,
		factStructuredOutputs: true,
		factReasoning:         true,
		factKnowledgeCutoff:   "2026-11",
		factSnapshots:         []string{"gemini-helium"},
	})
	wn := heliumPage.docs["whats_new"]
	if wn.Text == "" {
		t.Fatal("missing whats_new page")
	}
	if got := vendorHighlights(&wn, nil, 5); !reflect.DeepEqual(got, []string{"Adaptive reasoning"}) {
		t.Errorf("highlights = %q, want [Adaptive reasoning]", got)
	}
	wantFacts(t, "gemini-helium dep", heliumDep.facts, map[string]any{
		factStatus: "active", factReleasedAt: "2026-12-18",
	})
	wantFacts(t, "gemini-4-neon dep", neonDep.facts, map[string]any{
		factStatus: "preview", factReleasedAt: "2026-11-18", factReplacement: "gemini-helium",
	})
	wantFacts(t, "gemini-3-pro-preview dep", proDep.facts, map[string]any{
		factStatus: "retired", factRetiresAt: "2026-03-09", factReplacement: "gemini-helium",
	})
}

func TestDocsFormatDriftErrors(t *testing.T) {
	t.Run("google no models parsed", func(t *testing.T) {
		const base = "https://ai.google.dev/gemini-api/docs"
		c, _ := newFakeWeb(t, map[string]string{
			base + "/models.md.txt":               "# Models\n\n- [Gemini](/docs/models/gemini-helium)\n",
			base + "/models/gemini-helium.md.txt": "# Gemini Helium\n\nNo table here.\n",
		})
		_, err := googleDocs(context.Background(), c, testNow)
		if err == nil || !strings.Contains(err.Error(), "no models parsed") {
			t.Fatalf("err = %v, want no models parsed", err)
		}
	})
	t.Run("google no deprecations parsed", func(t *testing.T) {
		const base = "https://ai.google.dev/gemini-api/docs"
		c, _ := newFakeWeb(t, map[string]string{
			base + "/models.md.txt":                "# Models\n\n{% card href=\"/docs/models/gemini-4-argon\" /%}\n",
			base + "/models/gemini-4-argon.md.txt": testdata(t, "google/gemini-4-argon.md.txt"),
			base + "/deprecations.md.txt":          "# Deprecations\n\nNo table here.\n",
		})
		_, err := googleDocs(context.Background(), c, testNow)
		if err == nil || !strings.Contains(err.Error(), "no deprecations parsed") {
			t.Fatalf("err = %v, want no deprecations parsed", err)
		}
	})
	t.Run("openai no models parsed", func(t *testing.T) {
		const base = "https://developers.openai.com/api/docs"
		c, _ := newFakeWeb(t, map[string]string{
			base + "/models.md":       "# Models\n\n[GPT](/api/docs/models/gpt-9.md)\n",
			base + "/models/gpt-9.md": "# GPT-9\n\nUnrecognized format.\n",
		})
		_, err := openAIDocs(context.Background(), c, testNow)
		if err == nil || !strings.Contains(err.Error(), "no models parsed") {
			t.Fatalf("err = %v, want no models parsed", err)
		}
	})
	t.Run("openai no deprecations parsed", func(t *testing.T) {
		const base = "https://developers.openai.com/api/docs"
		c, _ := newFakeWeb(t, map[string]string{
			base + "/models.md":             "# Models\n\n[GPT](/api/docs/models/gpt-6.1-sol.md)\n",
			base + "/models/gpt-6.1-sol.md": testdata(t, "openai/gpt-6.1-sol.md"),
			base + "/deprecations.md":       "# Deprecations\n\nNo table here.\n",
		})
		_, err := openAIDocs(context.Background(), c, testNow)
		if err == nil || !strings.Contains(err.Error(), "no deprecations parsed") {
			t.Fatalf("err = %v, want no deprecations parsed", err)
		}
	})
}

func TestHeadingStripsAttributes(t *testing.T) {
	for in, want := range map[string]string{
		"## Key features {#key-features}":        "Key features",
		"### Deprecated models {% id=\"dep\" %}": "Deprecated models",
		"# Gemini Helium":                        "Gemini Helium",
	} {
		level, got := heading(in)
		if level == 0 || got != want {
			t.Errorf("heading(%q) = (%d, %q), want (_, %q)", in, level, got, want)
		}
	}
}

func TestCatalogVendors(t *testing.T) {
	const mdJSON = `{
  "anthropic": {
    "models": {
      "claude-opus-5-6": {"id": "claude-opus-5-6", "name": "Claude Opus 5.6", "modalities": {"input": ["text"], "output": ["text"]}, "limit": {"context": 1000000, "output": 128000}}
    }
  },
  "mistral": {
    "models": {
      "mistral-5-flash": {"id": "mistral-5-flash", "name": "Mistral 5 Flash", "release_date": "2026-12-17", "modalities": {"input": ["text", "image"], "output": ["text"]}, "limit": {"context": 1048576, "output": 256000}},
      "open-mistral-7b": {"id": "open-mistral-7b", "name": "Open Mistral 7B", "modalities": {"input": ["text"], "output": ["text"]}},
      "mistral-embed": {"id": "mistral-embed", "name": "Mistral Embed", "modalities": {"input": ["text"], "output": ["text"]}, "limit": {"context": 8000, "output": 3072}},
      "mistral-ocr2": {"id": "mistral-ocr2", "name": "Mistral OCR 2", "modalities": {"input": ["text", "image"], "output": ["text"]}},
      "voxtral-mini-tts-latest": {"id": "voxtral-mini-tts-latest", "name": "Voxtral TTS", "modalities": {"input": ["text"], "output": ["audio"]}},
      "zai-glm-5-4": {"id": "zai-glm-5-4", "name": "GLM 5.4", "modalities": {"input": ["text"], "output": ["text"]}},
      "deepseek-v4-1-flash-1017": {"id": "deepseek-v4-1-flash-1017", "name": "DeepSeek", "modalities": {"input": ["text"], "output": ["text"]}}
    }
  },
  "moonshotai": {
    "models": {
      "kimi-k3.1-pro": {"id": "kimi-k3.1-pro", "name": "Kimi K3.1 Pro", "release_date": "2026-10-23", "modalities": {"input": ["text", "image"], "output": ["text"]}, "limit": {"context": 262144, "output": 65536}}
    }
  },
  "alibaba": {
    "models": {
      "qwen4-max": {"id": "qwen4-max", "name": "Qwen4 Max", "release_date": "2026-11-16", "modalities": {"input": ["text"], "output": ["text"]}, "limit": {"context": 1000000, "output": 262144}},
      "qwen-vl-ocr": {"id": "qwen-vl-ocr", "name": "Qwen OCR", "modalities": {"input": ["text", "image"], "output": ["text"]}},
      "qwen3-asr-flash": {"id": "qwen3-asr-flash", "name": "Qwen ASR", "modalities": {"input": ["audio"], "output": ["text"]}},
      "qwen3-omni-flash": {"id": "qwen3-omni-flash", "name": "Qwen3 Omni", "modalities": {"input": ["text", "audio"], "output": ["text", "audio"]}},
      "qwen3-reranker-8b": {"id": "qwen3-reranker-8b", "name": "Qwen3 Reranker", "modalities": {"input": ["text"], "output": ["text"]}},
      "qwen3guard-gen-8b": {"id": "qwen3guard-gen-8b", "name": "Qwen3Guard", "modalities": {"input": ["text"], "output": ["text"]}},
      "qwen-text-embeddings": {"id": "qwen-text-embeddings", "name": "Qwen Embeddings", "modalities": {"input": ["text"], "output": ["text"]}},
      "kimi-k3": {"id": "kimi-k3", "name": "Kimi K3", "modalities": {"input": ["text"], "output": ["text"]}},
      "ZHIPU/GLM-5.2": {"id": "ZHIPU/GLM-5.2", "name": "GLM 5.2", "modalities": {"input": ["text"], "output": ["text"]}}
    }
  },
  "minimax": {
    "models": {
      "MiniMax-M4": {"id": "MiniMax-M4", "name": "MiniMax-M4", "release_date": "2026-12-03", "modalities": {"input": ["text"], "output": ["text"]}, "limit": {"context": 1000000, "output": 262144}},
      "DeepSeek-Flash": {"id": "DeepSeek-Flash", "name": "DeepSeek Flash", "modalities": {"input": ["text"], "output": ["text"]}}
    }
  }
}`
	const orJSON = `{
  "data": [
    {"id": "anthropic/claude-opus-5-6", "name": "Anthropic: Claude Opus 5.6", "context_length": 1000000, "architecture": {"input_modalities": ["text"], "output_modalities": ["text"]}},
    {"id": "meta/muse-glimmer-1.5", "name": "Meta: Muse Glimmer 1.5", "context_length": 1048576, "top_provider": {"max_completion_tokens": 131072}, "architecture": {"input_modalities": ["text", "image"], "output_modalities": ["text"]}},
    {"id": "meta-llama/llama-4-maverick", "name": "Meta: Llama 4 Maverick", "context_length": 1048576, "top_provider": {"max_completion_tokens": 65536}, "architecture": {"input_modalities": ["text", "image"], "output_modalities": ["text"]}},
    {"id": "meta-llama/llama-guard-4-12b", "name": "Meta: Llama Guard 4", "context_length": 131072, "architecture": {"input_modalities": ["text"], "output_modalities": ["text"]}},
    {"id": "meta-llama/llama-guard3-8b", "name": "Meta: Llama Guard 3", "context_length": 131072, "architecture": {"input_modalities": ["text"], "output_modalities": ["text"]}},
    {"id": "meta-llama/llamaguard-7b", "name": "Meta: LlamaGuard 7B", "context_length": 4096, "architecture": {"input_modalities": ["text"], "output_modalities": ["text"]}},
    {"id": "meta/muse-glimmer-1.5:batch", "name": "Meta: Muse Glimmer 1.5 (batch)", "context_length": 1048576, "architecture": {"input_modalities": ["text"], "output_modalities": ["text"]}},
    {"id": "z-ai/glm-5.4", "name": "Z.ai: GLM 5.4", "context_length": 1000000, "top_provider": {"max_completion_tokens": 131072}, "architecture": {"input_modalities": ["text"], "output_modalities": ["text"]}},
    {"id": "deepseek/deepseek-v4.1-flash", "name": "DeepSeek: DeepSeek V4.1 Flash", "context_length": 1048576, "top_provider": {"max_completion_tokens": 393216}, "architecture": {"input_modalities": ["text"], "output_modalities": ["text"]}},
    {"id": "deepseek/deepseek-v4.1-flash:free", "name": "DeepSeek: Free", "context_length": 1048576, "architecture": {"input_modalities": ["text"], "output_modalities": ["text"]}},
    {"id": "mistralai/new-family-1", "name": "Mistral: New Family 1", "context_length": 262144, "top_provider": {"max_completion_tokens": 65536}, "architecture": {"input_modalities": ["text"], "output_modalities": ["text"]}}
  ]
}`
	c, _ := newFakeWeb(t, map[string]string{
		modelsDevURL:  mdJSON,
		openRouterURL: orJSON,
	})
	mdObs, err := modelsDev(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	md := byID(mdObs)
	if len(md) != 6 {
		t.Fatalf("modelsDev parsed %d models, want 6: %v", len(md), md)
	}
	if md["claude-opus-5-6"].listed {
		t.Error("first-party vendor anthropic must not be listed by models.dev")
	}
	for id, wantVendor := range map[string]string{
		"mistral-5-flash": "mistral",
		"open-mistral-7b": "mistral",
		"kimi-k3.1-pro":   "moonshot",
		"qwen4-max":       "alibaba",
		"minimax-m4":      "minimax",
	} {
		o, ok := md[id]
		if !ok || !o.listed || o.vendor != wantVendor {
			t.Errorf("modelsDev[%s] = %+v, want listed vendor %s", id, o, wantVendor)
		}
	}
	orObs, err := openRouter(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	orMap := byID(orObs)
	if len(orMap) != 6 {
		t.Fatalf("openRouter parsed %d models, want 6: %v", len(orMap), orMap)
	}
	if orMap["claude-opus-5-6"].listed {
		t.Error("first-party vendor anthropic must not be listed by openrouter")
	}
	for id, wantVendor := range map[string]string{
		"muse-glimmer-1.5":    "meta",
		"llama-4-maverick":    "meta",
		"glm-5.4":             "zai",
		"deepseek-v4.1-flash": "deepseek",
		"new-family-1":        "mistral",
	} {
		o, ok := orMap[id]
		if !ok || !o.listed || o.vendor != wantVendor {
			t.Errorf("openRouter[%s] = %+v, want listed vendor %s", id, o, wantVendor)
		}
	}

	emptyClient, _ := newFakeWeb(t, map[string]string{
		modelsDevURL:  `{}`,
		openRouterURL: `{"data":[]}`,
	})
	if _, err := modelsDev(context.Background(), emptyClient); err == nil || !strings.Contains(err.Error(), "no models parsed") {
		t.Errorf("empty modelsDev err = %v, want no models parsed", err)
	}
	if _, err := openRouter(context.Background(), emptyClient); err == nil || !strings.Contains(err.Error(), "no models parsed") {
		t.Errorf("empty openRouter err = %v, want no models parsed", err)
	}
}
