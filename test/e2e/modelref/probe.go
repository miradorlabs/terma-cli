package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
)

type probeCase struct {
	name string
	path string
	body map[string]any
}

type delMarker struct{}

var del = delMarker{}

type probeTarget struct {
	url       string
	headers   map[string]string
	base      map[string]any
	cases     []probeCase
	shape     func(body []byte) ResponseShape
	streamEnd string
	stream    func(base map[string]any) (url string, body map[string]any)
	count     func(ctx context.Context, c *client, text string) (int, error)
}

func runProbes(ctx context.Context, c *client, t probeTarget, endpoint string, now time.Time) *Probes {
	p := &Probes{At: now, Endpoint: endpoint, Params: map[string]ProbeResult{}, unanswered: map[string]bool{}}
	for _, pc := range t.cases {
		body := merge(t.base, pc.body)
		url := t.url
		if pc.path != "" {
			url = pc.path
		}
		resp, err := c.post(ctx, url, t.headers, body)
		if err != nil {
			p.unanswered[pc.name] = true
			p.Errors = append(p.Errors, pc.name+": not answered")
			if pc.name == "baseline" {
				return unanswered(p, t)
			}
			continue
		}
		if retryable(resp.Status) {
			p.unanswered[pc.name] = true
			p.Errors = append(p.Errors, pc.name+": "+http.StatusText(resp.Status))
			if pc.name == "baseline" {
				return unanswered(p, t)
			}
			continue
		}
		r := ProbeResult{Accepted: resp.Status/100 == 2, Status: resp.Status}
		if !r.Accepted {
			r.Error = apiError(resp.Body)
		}
		if pc.name == "baseline" && !r.Accepted {
			p.Params = map[string]ProbeResult{}
			if !keyRefusal(r.Status, r.Error) {
				p.Unavailable = fmt.Sprintf("%d %s", r.Status, r.Error)
				return p
			}
			p.Errors = append(p.Errors, fmt.Sprintf("baseline: %d %s", r.Status, http.StatusText(r.Status)))
			p.keyRefused = true
			return unanswered(p, t)
		}
		if !r.Accepted && keyRefusal(r.Status, r.Error) {
			p.Errors = append(p.Errors, fmt.Sprintf("%s: %d %s", pc.name, r.Status, http.StatusText(r.Status)))
			p.keyRefused = true
			return unansweredFrom(p, t)
		}
		p.Params[pc.name] = r
		if pc.name == "baseline" && r.Accepted && t.shape != nil {
			s := t.shape(resp.Body)
			s.Headers = headerNames(resp.Header)
			p.Response = &s
		}
	}
	streamComplete := t.stream == nil
	if p.Response != nil && t.stream != nil {
		url, body := t.stream(t.base)
		resp, err := c.post(ctx, url, t.headers, body)
		switch {
		case err != nil || retryable(resp.Status):
			p.streamMissed = true
			p.Errors = append(p.Errors, "stream: not answered")
		case resp.Status/100 == 2:
			p.Response.StreamEvents, streamComplete = streamEvents(resp.Body, t.streamEnd)
		}
	}
	if t.count != nil {
		p.Tokens = map[string]int{}
		for _, text := range corpus {
			n, err := t.count(ctx, c, text.text)
			if err != nil {
				p.Errors = append(p.Errors, "tokens "+text.name+": "+err.Error())
				p.Tokens = nil
				break
			}
			p.Tokens[text.name] = n
		}
	}
	p.complete = p.Params["baseline"].Accepted && len(p.Params) > 1 && len(p.Params) == len(t.cases) &&
		len(p.Errors) == 0 && p.Response != nil && p.Response.Model != "" && len(p.Response.UsageKeys) > 0 &&
		streamComplete
	for _, c := range corpus {
		if p.Tokens[c.name] <= 0 {
			p.complete = false
		}
	}
	return p
}

func unanswered(p *Probes, t probeTarget) *Probes {
	p.Params = map[string]ProbeResult{}
	for _, c := range t.cases {
		p.unanswered[c.name] = true
	}
	p.streamMissed = true
	return p
}

func unansweredFrom(p *Probes, t probeTarget) *Probes {
	for _, c := range t.cases {
		if _, ok := p.Params[c.name]; !ok {
			p.unanswered[c.name] = true
		}
	}
	p.streamMissed = true
	return p
}

func keyRefusal(status int, msg string) bool {
	switch status {
	case http.StatusUnauthorized, http.StatusPaymentRequired:
		return true
	}
	m := strings.ToLower(msg)
	for _, w := range []string{"credit", "billing", "quota", "api key", "api_key", "x-api-key"} {
		if strings.Contains(m, w) {
			return true
		}
	}
	return false
}

func keepUnobserved(old, p *Probes) *Probes {
	if old == nil {
		return p
	}
	if p.unanswered["baseline"] && p.Unavailable == "" {
		p.Unavailable = old.Unavailable
	}
	for name := range p.unanswered {
		if r, ok := old.Params[name]; ok {
			p.Params[name] = r
		}
	}
	switch {
	case p.Response == nil && p.unanswered["baseline"]:
		p.Response = old.Response
	case p.Response != nil && p.streamMissed && old.Response != nil:
		p.Response.StreamEvents = old.Response.StreamEvents
	}
	if p.Tokens == nil {
		p.Tokens = old.Tokens
	}
	if reflectEqual(probeView(old), probeView(p)) {
		kept := *old
		kept.Errors = p.Errors
		kept.complete = p.complete
		return &kept
	}
	return p
}

func merge(base, patch map[string]any) map[string]any {
	out := maps.Clone(base)
	for k, v := range patch {
		if _, ok := v.(delMarker); ok {
			delete(out, k)
			continue
		}
		if pm, ok := v.(map[string]any); ok {
			if bm, ok := out[k].(map[string]any); ok {
				out[k] = merge(bm, pm)
				continue
			}
		}
		out[k] = v
	}
	return out
}

func apiError(body []byte) string {
	var v map[string]any
	msg := ""
	if json.Unmarshal(body, &v) == nil {
		switch e := v["error"].(type) {
		case map[string]any:
			msg, _ = e["message"].(string)
		case string:
			msg = e
		}
		if msg == "" {
			msg, _ = v["message"].(string)
		}
	}
	if msg == "" {
		msg = strings.TrimSpace(string(body))
	}
	msg = reRequestID.ReplaceAllString(msg, "<id>")
	if r := []rune(msg); len(r) > 400 {
		msg = string(r[:400]) + "…"
	}
	return msg
}

var reRequestID = regexp.MustCompile(`\b(?:req|msg|resp|chatcmpl)_[A-Za-z0-9]+\b|\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b`)

func headerNames(h http.Header) []string {
	var out []string
	for k := range h {
		lk := strings.ToLower(k)
		for _, s := range []string{"ratelimit", "request-id", "retry-after", "processing", "anthropic", "openai", "model", "x-goog", "x-xai", "x-grok"} {
			if strings.Contains(lk, s) {
				out = append(out, lk)
				break
			}
		}
	}
	sort.Strings(out)
	return out
}

func streamEvents(body []byte, terminal string) ([]string, bool) {
	var out []string
	sc := bufio.NewScanner(bytes.NewReader(body))
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	var event string
	var ended, failed bool
	for sc.Scan() {
		line := sc.Text()
		if line == "" {
			event = ""
			continue
		}
		if name, ok := strings.CutPrefix(line, "event:"); ok {
			event = strings.TrimSpace(name)
			continue
		}
		data, ok := strings.CutPrefix(line, "data:")
		if !ok {
			continue
		}
		data = strings.TrimSpace(data)
		var payload struct {
			Type     string `json:"type"`
			Object   string `json:"object"`
			Error    any    `json:"error"`
			Response struct {
				Incomplete struct {
					Reason string `json:"reason"`
				} `json:"incomplete_details"`
			} `json:"response"`
		}
		name := event
		if data == "[DONE]" {
			name = data
		} else if err := json.Unmarshal([]byte(data), &payload); err != nil {
			failed = true
			continue
		} else if name == "" {
			name = payload.Type
			if name == "" {
				name = payload.Object
			}
		}
		if name != "" && !slices.Contains(out, name) {
			out = append(out, name)
		}
		if payload.Error != nil || name == "error" || name == "response.failed" {
			failed = true
		}
		if name == "response.incomplete" {
			ended = terminal == "response.completed" && payload.Response.Incomplete.Reason == "max_output_tokens"
			failed = failed || !ended
		} else if name == terminal && terminal != "" {
			ended = true
		}
	}
	return out, ended && !failed && sc.Err() == nil && len(out) > 1
}

func usageKeys(u any) []string {
	var out []string
	var walk func(prefix string, v any)
	walk = func(prefix string, v any) {
		m, ok := v.(map[string]any)
		if !ok {
			if prefix != "" {
				out = append(out, prefix)
			}
			return
		}
		for k, x := range m {
			p := k
			if prefix != "" {
				p = prefix + "." + k
			}
			walk(p, x)
		}
	}
	walk("", u)
	sort.Strings(out)
	return out
}

func tokenizerLike(snaps map[string]*Snapshot) {
	type counted struct {
		id     string
		tokens map[string]int
	}
	var all []counted
	for id, s := range snaps {
		if s.API != nil && s.API.Probes != nil && len(s.API.Probes.Tokens) == len(corpus) {
			all = append(all, counted{id, s.API.Probes.Tokens})
		}
	}
	for _, s := range snaps {
		if s.API != nil && s.API.Probes != nil && len(s.API.Probes.Tokens) != len(corpus) {
			s.API.Probes.TokenizerLike = nil
		}
	}
	for _, a := range all {
		var like []string
		for _, b := range all {
			if a.id != b.id && snaps[a.id].Vendor == snaps[b.id].Vendor && maps.Equal(a.tokens, b.tokens) {
				like = append(like, b.id)
			}
		}
		sort.Strings(like)
		snaps[a.id].API.Probes.TokenizerLike = like
	}
}
