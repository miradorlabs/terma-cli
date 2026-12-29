package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/e2e"
)

func claudeBuild(version string, checks ...string) night {
	n := night{attempted: []buildID{{"claude", version}}, profiles: []e2e.Profile{claudeProfile(version, "Be brief in "+version, nil, "", "")}}
	for _, id := range checks {
		n.history = append(n.history, HistoryEntry{Harness: "claude", Version: version, Capability: id, Platform: "darwin/arm64", Result: "pass"})
	}
	return n
}

func slackText(a Announcement) string {
	var text []string
	for _, b := range a.Slack.Blocks {
		if b.Text != nil {
			text = append(text, b.Text.Text)
		}
	}
	return strings.Join(text, "\n")
}

func TestReleaseOutOfTriesIsReportedHeld(t *testing.T) {
	t.Setenv("TERMA_REFERENCE_MAX_ATTEMPTS", "")
	t.Setenv("GITHUB_REPOSITORY", "miradorlabs/terma-cli")
	t.Setenv("GITHUB_RUN_ID", "42")
	run := releasePublisher(t, t.TempDir())
	run(claudeBuild("1.0.0", "relay.telemetry", "relay.subagents"))
	stuck := claudeBuild("1.0.1", "relay.telemetry")
	for try := 1; try <= 3; try++ {
		if news := run(stuck); len(news) != 0 {
			t.Fatalf("try %d, with more to come, posted %+v", try, news)
		}
	}
	news := run(stuck)
	if len(news) != 1 || news[0].Held == nil || news[0].Text != "" {
		t.Fatalf("the last try reported %+v", news)
	}
	text := slackText(news[0])
	for _, want := range []string{"*Claude Code 1.0.1* was not announced after 4 tries", "Subagents' work attributed to their session (macOS arm64)",
		"`claude=1.0.1`", "5 more releases"} {
		if !strings.Contains(text, want) {
			t.Errorf("no %q in:\n%s", want, text)
		}
	}
	if strings.Contains(text, "is out") || strings.Contains(news[0].Slack.Text, "is out") {
		t.Errorf("reads as a release post:\n%s", text)
	}
	var urls []string
	for _, b := range news[0].Slack.Blocks {
		for _, e := range b.Elements {
			urls = append(urls, e.URL)
		}
	}
	if want := []string{"https://github.com/miradorlabs/terma-cli/actions/workflows/reference.yml", "https://github.com/miradorlabs/terma-cli/actions/runs/42"}; !slices.Equal(urls, want) {
		t.Errorf("links %q, want %q", urls, want)
	}
	if news := run(night{}); len(news) != 0 {
		t.Errorf("a run that did not try it reported it again: %+v", news)
	}
	if news := run(claudeBuild("1.0.1", "relay.telemetry", "relay.subagents")); len(news) != 1 || news[0].Held != nil {
		t.Errorf("the run by hand that completed it posted %+v", news)
	}
}

func TestReleaseWithNothingToCompareIsReportedHeldAtOnce(t *testing.T) {
	run := releasePublisher(t, t.TempDir())
	run(night{attempted: []buildID{{"claude", "1.0.0"}}})
	news := run(claudeBuild("1.0.1", "relay.telemetry"))
	if len(news) != 1 || news[0].Held == nil {
		t.Fatalf("a release no retry is coming for: %+v", news)
	}
	text := slackText(news[0])
	for _, want := range []string{"after 1 try", "no earlier complete release to compare it with", "`claude=1.0.0,1.0.1`"} {
		if !strings.Contains(text, want) {
			t.Errorf("no %q in:\n%s", want, text)
		}
	}
}

func TestHeldReleaseSaysWhatItsCaptureLacks(t *testing.T) {
	t.Setenv("TERMA_REFERENCE_MAX_ATTEMPTS", "1")
	id := buildID{"claude", "1.0.1"}
	unfinished := claudeBuild("1.0.1", "relay.telemetry")
	unfinished.unfinished = []buildID{id}
	for want, n := range map[string]night{
		"its capture failed":                 {attempted: []buildID{id}},
		"part of its capture did not finish": unfinished,
		"no compatibility check ran":         claudeBuild("1.0.1"),
	} {
		run := releasePublisher(t, t.TempDir())
		run(claudeBuild("1.0.0", "relay.telemetry"))
		if news := run(n); len(news) != 1 || news[0].Held == nil || !strings.Contains(slackText(news[0]), want) {
			t.Errorf("want %q, reported %+v", want, news)
		}
	}
}

func TestSupersededDesktopReleaseIsNotReportedHeld(t *testing.T) {
	t.Setenv("TERMA_REFERENCE_MAX_ATTEMPTS", "1")
	run := releasePublisher(t, t.TempDir())
	try := func(v string) []Announcement {
		return run(night{attempted: []buildID{{"codex-desktop", v}}})
	}
	try("26.1212.1")
	if news := try("26.1212.3"); len(news) != 1 || !strings.Contains(slackText(news[0]), "until the next release") {
		t.Errorf("the newest: %+v", news)
	}
	if news := try("26.1212.2"); len(news) != 0 {
		t.Errorf("one no run could post any more: %+v", news)
	}
}
