package main

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

var google = &vendor{
	id: "google", name: "Google",
	docsURL:      "https://ai.google.dev/gemini-api/docs/models",
	changelogURL: "https://ai.google.dev/gemini-api/docs/changelog",
	changelogMD:  "https://ai.google.dev/gemini-api/docs/changelog.md.txt",
	changelogDate: func(h string, level int, _ *dateState) string {
		if level == 2 {
			return isoDate(h)
		}
		return ""
	},
	openrouter: []string{"google"}, modelsdev: "google",
	keyEnv: "GEMINI_API_KEY",
	index:  googleIndex,
	docs:   googleDocs,
	api:    googleAPI,
	probe:  googleProbe,
}

const googleDocsBase = "https://ai.google.dev/gemini-api/docs"

var (
	reGoogleModelLink = regexp.MustCompile(`(?:href="|\]\()/docs/models/([a-z0-9][a-z0-9.\-]*)`)
	reGoogleWhatsNew  = regexp.MustCompile(`\]\((/docs/whats-new-[a-z0-9.\-]+)\)`)
)

func googleIndex(ctx context.Context, c *client) ([]string, error) {
	index, err := c.text(ctx, googleDocsBase+"/models.md.txt")
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, m := range reGoogleModelLink.FindAllStringSubmatch(index, -1) {
		if !slices.Contains(ids, m[1]) {
			ids = append(ids, m[1])
		}
	}
	if len(ids) == 0 {
		return nil, fmt.Errorf("%s: no model links", googleDocsBase+"/models")
	}
	return ids, nil
}

func googleDocs(ctx context.Context, c *client, now time.Time) ([]observation, error) {
	ids, err := googleIndex(ctx, c)
	if err != nil {
		return nil, err
	}
	var out []observation
	for _, id := range ids {
		url := googleDocsBase + "/models/" + id
		text, err := c.text(ctx, url+".md.txt")
		if errors.Is(err, errNotFound) {
			out = append(out, observation{source: "google-docs", vendor: "google", id: id, url: url, listed: true, stale: true})
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, o := range googlePage(text, url) {
			if wn := reGoogleWhatsNew.FindStringSubmatch(text); wn != nil {
				wurl := "https://ai.google.dev/gemini-api" + wn[1]
				if t, err := c.text(ctx, wurl+".md.txt"); err == nil {
					o.docs["whats_new"] = pageRead("What's new", wurl, t)
				} else if !errors.Is(err, errNotFound) {
					return nil, err
				}
			}
			out = append(out, o)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%s: no models parsed", googleDocsBase+"/models")
	}
	dep := googleDocsBase + "/deprecations"
	text, err := c.text(ctx, dep+".md.txt")
	if errors.Is(err, errNotFound) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	deps := googleDeprecations(text, dep, now)
	if len(deps) == 0 {
		return nil, fmt.Errorf("%s: no deprecations parsed", dep)
	}
	return append(out, deps...), nil
}

var (
	reGoogleContextWindow = regexp.MustCompile(`(?s)Context window[^*]*\*\*\s*([\d,]+)`)
	reGoogleMaxInput      = regexp.MustCompile(`(?s)Input token limit\*\*\s*([\d,]+)`)
	reGoogleMaxOutput     = regexp.MustCompile(`(?s)(?:Max output|Output token limit)\*\*\s*([\d,]+)`)
	reGoogleBadge         = regexp.MustCompile(`(?s)\[\*\*([^*]+)\*\*\][^{]*\{% badge ([^%]*)/%\}`)
	reGoogleCapHeader     = regexp.MustCompile(`(?m)^\s*(?:\[\*\*([^*]+)\*\*\]\([^)]*\)|\*\*([^*]+)\*\*)\s*$`)
)

func googlePage(text, url string) []observation {
	var out []observation
	title := ""
	if m := reOpenAITitle.FindStringSubmatch(text); m != nil {
		_, title = heading(m[0])
	}
	desc := ""
	for p := range strings.SplitSeq(text, "\n\n") {
		p = strings.TrimSpace(p)
		if strings.HasPrefix(p, "## ") {
			break
		}
		if p != "" && !strings.HasPrefix(p, "#") && !strings.HasPrefix(p, ">") && !strings.HasPrefix(p, "{%") && !strings.HasPrefix(p, "<") {
			desc = plain(p)
			break
		}
	}
	for _, tbl := range embeddedTables(text) {
		props := googleProps(tbl.rows)
		code := codeSpans(props["model code"])
		if len(code) == 0 {
			continue
		}
		f := map[string]any{}
		setFact(f, factName, title)
		setFact(f, factDescription, desc)
		types := props["supported data types"]
		in, outs := "", ""
		if i := strings.Index(types, "**Inputs**"); i >= 0 {
			in = types[i+len("**Inputs**"):]
			if j := strings.Index(in, "**Output"); j >= 0 {
				outs = in[j:]
				in = in[:j]
			}
		}
		outs = strings.TrimPrefix(strings.TrimPrefix(outs, "**Outputs**"), "**Output**")
		setFact(f, factInputModalities, words(in))
		setFact(f, factOutputModalities, words(outs))
		limits := props["token limits"]
		if m := reGoogleContextWindow.FindStringSubmatch(limits); m != nil {
			if n, ok := tokenCount(m[1]); ok {
				f[factContextWindow] = n
			}
		} else if m := reGoogleMaxInput.FindStringSubmatch(limits); m != nil {
			if n, ok := tokenCount(m[1]); ok {
				f[factMaxInput] = n
			}
		}
		if m := reGoogleMaxOutput.FindStringSubmatch(limits); m != nil {
			if n, ok := tokenCount(m[1]); ok {
				f[factMaxOutput] = n
			}
		}
		supported, unsupported := googleCapabilities(props["capabilities"])
		setFact(f, factFeatures, supported)
		setFact(f, factUnsupported, unsupported)
		if len(supported)+len(unsupported) > 0 {
			f[factToolCalling] = slices.Contains(supported, "function calling")
			f[factStructuredOutputs] = slices.Contains(supported, "structured outputs")
			f[factReasoning] = slices.Contains(supported, "thinking")
		}
		setFact(f, factKnowledgeCutoff, isoDate(plain(props["knowledge cutoff"])))
		var versions []string
		for _, s := range codeSpans(props["versions"]) {
			versions = append(versions, s)
		}
		setFact(f, factSnapshots, versions)
		ins, _ := f[factInputModalities].([]string)
		os, _ := f[factOutputModalities].([]string)
		if !slices.Contains(ins, "text") || !slices.Equal(os, []string{"text"}) {
			continue
		}
		out = append(out, observation{source: "google-docs", vendor: "google", id: code[0], url: url, listed: true,
			facts: f, docs: map[string]Page{"overview": pageRead("Model page", url, text)}})
	}
	return out
}

func googleCapabilities(s string) (supported, unsupported []string) {
	if strings.Contains(s, "{% badge") {
		for _, capab := range reGoogleBadge.FindAllStringSubmatch(s, -1) {
			name := strings.ToLower(strings.TrimSpace(capab[1]))
			if strings.Contains(capab[2], `"not-supported"`) {
				unsupported = append(unsupported, name)
			} else {
				supported = append(supported, name)
			}
		}
		return supported, unsupported
	}
	locs := reGoogleCapHeader.FindAllStringSubmatchIndex(s, -1)
	for i, loc := range locs {
		name := strings.ToLower(plain(firstGroup(s, loc)))
		if name == "" || strings.HasSuffix(name, ":") {
			continue
		}
		end := len(s)
		if i+1 < len(locs) {
			end = locs[i+1][0]
		}
		for line := range strings.SplitSeq(s[loc[1]:end], "\n") {
			st := strings.ToLower(strings.TrimSpace(line))
			if st == "" {
				continue
			}
			if strings.HasPrefix(st, "not-supported") || strings.HasPrefix(st, "not supported") {
				unsupported = append(unsupported, name)
			} else if strings.HasPrefix(st, "supported") {
				supported = append(supported, name)
			}
			break
		}
	}
	return supported, unsupported
}

func googleProps(rows [][]string) map[string]string {
	props := map[string]string{}
	for _, row := range rows {
		if len(row) < 2 {
			continue
		}
		name := strings.ToLower(plain(row[0]))
		if i := strings.Index(name, "["); i >= 0 {
			name = strings.TrimSpace(name[:i])
		}
		props[name] = strings.Join(row[1:], "\n")
	}
	return props
}

func googleAPI(ctx context.Context, c *client, key string) ([]observation, error) {
	var out []observation
	token := ""
	for range 20 {
		url := "https://generativelanguage.googleapis.com/v1beta/models?pageSize=1000"
		if token != "" {
			url += "&pageToken=" + token
		}
		var page struct {
			Models        []map[string]any `json:"models"`
			NextPageToken string           `json:"nextPageToken"`
		}
		if err := c.getJSON(ctx, url, map[string]string{"x-goog-api-key": key}, &page); err != nil {
			return nil, err
		}
		for _, m := range page.Models {
			name, _ := m["name"].(string)
			id := strings.TrimPrefix(name, "models/")
			if id == "" {
				continue
			}
			f := map[string]any{}
			if s, ok := m["displayName"].(string); ok {
				setFact(f, factName, s)
			}
			if n, ok := m["inputTokenLimit"].(float64); ok && n > 0 {
				f[factMaxInput] = int64(n)
			}
			if n, ok := m["outputTokenLimit"].(float64); ok && n > 0 {
				f[factMaxOutput] = int64(n)
			}
			if b, ok := m["thinking"].(bool); ok {
				f[factReasoning] = b
			}
			out = append(out, observation{source: "google-api", vendor: "google", id: id,
				url: "https://generativelanguage.googleapis.com/v1beta/" + name, facts: f, listing: m})
		}
		if page.NextPageToken == "" {
			break
		}
		token = page.NextPageToken
	}
	return out, nil
}
