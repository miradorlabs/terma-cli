package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/e2e"
)

func modelBuild(version, model string, binary []string, checks bool) night {
	p := claudeProfile(version, "test", nil, "", "")
	for i, r := range p.Requests {
		p.Requests[i].Body = json.RawMessage(strings.ReplaceAll(string(r.Body), "claude-x", model))
	}
	facts := map[string]any{"form": "executable", "size_bytes": 1}
	if binary != nil {
		facts["models"] = binary
	}
	p.Binary, _ = json.Marshal(facts)
	n := night{profiles: []e2e.Profile{p}, listed: &listedModels{
		vendors: map[string]string{"anthropic": "Anthropic"},
		ids:     map[string]bool{"claude-opus-5-5": true, "claude-haiku-4-5": true},
	}}
	if checks {
		n.history = []HistoryEntry{{Harness: "claude", Version: version, Capability: "relay.telemetry", Platform: "darwin/arm64", Result: "pass"}}
	}
	return n
}

func TestReleaseNamesAnUnlistedModel(t *testing.T) {
	run := releasePublisher(t, t.TempDir())
	old := []string{"claude-opus-5-5", "claude-opus-1-0"}
	run(modelBuild("1.0.0", "claude-opus-5-5", old, true))

	next := modelBuild("1.0.1", "claude-opus-5-6", append([]string{"claude-opus-5-6", "claude-ember-1", "claude-haiku-4-5-20251001"}, old...), true)
	next.profiles[0].Probes = map[string]json.RawMessage{"prices": json.RawMessage(`{"claude-opus-5-6":{"input":4,"output":20,"unit":"USD per million tokens"}}`)}
	news := run(next)
	if len(news) != 1 || len(news[0].Unlisted) != 2 {
		t.Fatalf("sightings %+v", news)
	}
	if got := news[0].Unlisted[0]; got.ID != "claude-opus-5-6" || strings.Join(got.Uses, ", ") != "default model, priced $4 in / $20 out per Mtok" {
		t.Errorf("first sighting %+v", got)
	}
	if got := news[0].Unlisted[1]; got.ID != "claude-ember-1" || strings.Join(got.Uses, "") != "named in the build" {
		t.Errorf("second sighting %+v", got)
	}
	if s := news[0].Slack.Blocks[1].Text.Text; !strings.Contains(s, "`claude-opus-5-6`") || !strings.Contains(s, "Anthropic") {
		t.Errorf("Slack leads with %q", s)
	}
	if !strings.Contains(news[0].Slack.Text, "claude-opus-5-6") || !strings.Contains(news[0].Text, "claude-opus-5-6, not yet in Anthropic's docs") {
		t.Errorf("post %q, notification %q", news[0].Text, news[0].Slack.Text)
	}
	if news := run(modelBuild("1.0.2", "claude-opus-5-6", append([]string{"claude-opus-5-6", "claude-ember-1"}, old...), true)); len(news) != 1 || len(news[0].Unlisted) != 0 {
		t.Errorf("announced a sighting twice: %+v", news)
	}
}

func TestSightingSurvivesAHeldRelease(t *testing.T) {
	run := releasePublisher(t, t.TempDir())
	run(modelBuild("1.0.0", "claude-opus-5-5", nil, true))
	if news := run(modelBuild("1.0.1", "claude-opus-5-6", nil, false)); len(news) != 0 {
		t.Fatalf("announced without checks %+v", news)
	}
	news := run(modelBuild("1.0.2", "claude-opus-5-6", nil, true))
	if len(news) != 1 || len(news[0].Unlisted) != 1 || news[0].Unlisted[0].ID != "claude-opus-5-6" {
		t.Fatalf("the held release's model was lost: %+v", news)
	}
}

func TestUnknownIsNoSighting(t *testing.T) {
	run := releasePublisher(t, t.TempDir())
	run(modelBuild("1.0.0", "claude-opus-5-5", nil, true))
	first := modelBuild("1.0.1", "claude-opus-5-5", []string{"claude-opus-5-5", "claude-opus-1-0"}, true)
	if news := run(first); len(news) != 1 || len(news[0].Unlisted) != 0 {
		t.Errorf("the first scan of the binary read as news: %+v", news)
	}
	blind := modelBuild("1.0.2", "claude-opus-5-6", nil, true)
	blind.listed = nil
	if news := run(blind); len(news) != 1 || len(news[0].Unlisted) != 0 {
		t.Errorf("claimed a model is unlisted without the list: %+v", news)
	}
	foreign := modelBuild("1.0.3", "mistral-huge-4", nil, true)
	if news := run(foreign); len(news) != 1 || len(news[0].Unlisted) != 0 {
		t.Errorf("claimed a vendor we do not follow lists nothing: %+v", news)
	}
}
