package main

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/e2e"
)

func releasePublisher(t *testing.T, dir string) func(night) []Announcement {
	t.Helper()
	return func(n night) []Announcement {
		t.Helper()
		n.now = time.Now().UTC()
		news, err := publish(dir, n, options{site: "https://terma.ai"})
		if err != nil {
			t.Fatal(err)
		}
		return news
	}
}

func announced(news []Announcement) []Announcement {
	return slices.DeleteFunc(slices.Clone(news), func(a Announcement) bool { return a.Held != nil })
}

func TestBuildThatFailedToInstallIsNotBroken(t *testing.T) {
	t.Setenv("TERMA_REFERENCE_MAX_ATTEMPTS", "")
	dir := t.TempDir()
	run := releasePublisher(t, dir)
	run(night{attempted: []buildID{{"copilot", "1.0.118"}}})
	missing := night{attempted: []buildID{{"copilot", "1.0.119"}}}
	for attempt := 1; attempt <= 5; attempt++ {
		if news := run(missing); len(announced(news)) != 0 || (len(news) == 1) != (attempt >= 4) {
			t.Fatalf("attempt %d reported %+v", attempt, news)
		}
		var s Snapshot
		if err := readJSON(filepath.Join(dir, "copilot", "versions", "1.0.119.json"), &s); err != nil {
			t.Fatal(err)
		}
		if !s.Capture.Partial || s.Capture.Attempts != attempt || s.Capture.AnnouncedAt != nil {
			t.Fatalf("attempt %d published %+v", attempt, s.Capture)
		}
	}
}

func TestDeferredReleaseRecovers(t *testing.T) {
	dir := t.TempDir()
	run := releasePublisher(t, dir)
	run(night{profiles: []e2e.Profile{claudeProfile("1.0.0", "Before", nil, "", "")}})
	id := buildID{"claude", "1.0.1"}
	if news := run(night{attempted: []buildID{id}, unfinished: []buildID{id}}); len(news) != 0 {
		t.Fatalf("unfinished job announced %+v", news)
	}
	whole := night{attempted: []buildID{id}, profiles: []e2e.Profile{claudeProfile("1.0.1", "Be brief.", []string{"Bash"}, "", "")},
		history: []HistoryEntry{{Harness: "claude", Version: "1.0.1", Capability: "relay.telemetry", Result: "pass"}}}
	news := run(whole)
	if len(news) != 1 || news[0].Completed || news[0].Partial || news[0].Support != "supported" || news[0].Previous != "1.0.0" ||
		!strings.Contains(news[0].Slack.Text, "is out") || news[0].CompareURL == "" {
		t.Fatalf("recovered %+v", news)
	}
	if news := run(night{attempted: []buildID{id}, unfinished: []buildID{id}}); len(news) > 0 {
		t.Fatalf("unfinished recheck announced %+v", news)
	}
	var s Snapshot
	if err := readJSON(filepath.Join(dir, "claude", "versions", "1.0.1.json"), &s); err != nil {
		t.Fatal(err)
	}
	if s.Capture.Attempts != 3 || s.Capture.Partial || s.Capture.PendingPost || s.Capture.AnnouncedAt == nil {
		t.Errorf("unfinished recheck lost verified state: %+v", s.Capture)
	}
	if news := run(whole); len(news) > 0 {
		t.Errorf("announced again %+v", news)
	}
}

func TestOnlyLatestDesktopReleaseWaitsForRetries(t *testing.T) {
	t.Setenv("TERMA_REFERENCE_MAX_ATTEMPTS", "2")
	run := releasePublisher(t, t.TempDir())
	attempt := func(version string) []Announcement {
		return run(night{attempted: []buildID{{"codex-desktop", version}}})
	}
	for _, version := range []string{"26.1212.32238", "26.1212.41233", "26.1212.41730", "26.1212.42035", "26.1212.41730"} {
		if news := attempt(version); len(news) != 0 {
			t.Fatalf("%s announced %+v", version, news)
		}
	}
	if news := attempt("26.1212.42035"); len(news) != 1 || news[0].Held == nil {
		t.Errorf("last attempt reported %+v", news)
	}
}

func TestReleaseComparesWithLastCompleteCapture(t *testing.T) {
	run := releasePublisher(t, t.TempDir())
	run(night{profiles: []e2e.Profile{claudeProfile("1.0.0", "Before", []string{"Bash"}, "", "")}})
	run(night{attempted: []buildID{{"claude", "1.0.1"}}})
	news := run(night{profiles: []e2e.Profile{claudeProfile("1.0.2", "After", []string{"Bash", "Monitor"}, "", "")}, history: []HistoryEntry{
		{Harness: "claude", Version: "1.0.2", Capability: "relay.telemetry", Result: "pass"},
	}})
	if len(news) != 1 || news[0].Previous != "1.0.0" || !strings.Contains(news[0].CompareURL, "1.0.0...1.0.2") || news[0].Changes == 0 {
		t.Fatalf("compared against incomplete predecessor %+v", news)
	}
}

func TestAnnouncementRequiresThePreviousPlatformsChecks(t *testing.T) {
	run := releasePublisher(t, t.TempDir())
	build := func(version string) night {
		return night{profiles: []e2e.Profile{claudeProfile(version, "test", nil, "", "")}, history: []HistoryEntry{
			{Harness: "claude", Version: version, Capability: "relay.telemetry", Platform: "darwin/arm64", Result: "pass"},
			{Harness: "claude", Version: version, Capability: "relay.telemetry", Platform: "linux/amd64", Result: "pass"},
		}}
	}
	run(build("1.0.0"))
	missing := build("1.0.1")
	missing.history = missing.history[:1]
	if news := run(missing); len(news) != 0 {
		t.Fatalf("missing platform announced %+v", news)
	}
	again := build("1.0.2")
	again.history = again.history[:1]
	if news := run(again); len(news) != 0 {
		t.Fatalf("consecutive missing platform announced %+v", news)
	}
	skipped := build("1.0.1")
	skipped.history[1].Result = "not run"
	if news := run(skipped); len(news) != 0 {
		t.Fatalf("skipped platform announced %+v", news)
	}
	if news := run(build("1.0.1")); len(news) != 1 || news[0].Checks != 2 || news[0].Passed != 2 {
		t.Fatalf("completed platform checks %+v", news)
	}
}

func TestRetiredCheckDoesNotHoldLaterReleases(t *testing.T) {
	run := releasePublisher(t, t.TempDir())
	build := func(version string, checks ...string) night {
		n := night{profiles: []e2e.Profile{claudeProfile(version, "test", nil, "", "")}}
		for _, id := range checks {
			n.history = append(n.history, HistoryEntry{Harness: "claude", Version: version, Capability: id, Platform: "darwin/arm64", Result: "pass"})
		}
		return n
	}
	run(build("1.0.0", "relay.telemetry", "relay.subagents", "relay.concurrent_projects"))
	if news := run(build("1.0.1", "relay.telemetry", "relay.subagents")); len(news) != 1 {
		t.Fatalf("a check the suite no longer has held the release: %+v", news)
	}
	if news := run(build("1.0.2", "relay.telemetry")); len(news) != 0 {
		t.Fatalf("a check the suite still has was not waited for: %+v", news)
	}
}

func TestSlackExplainsGlobalModeFailure(t *testing.T) {
	t.Setenv("GITHUB_RUN_ID", "808")
	t.Setenv("GITHUB_REPOSITORY", "org/cli")
	run := releasePublisher(t, t.TempDir())
	run(night{profiles: []e2e.Profile{claudeProfile("1.0.0", "test", nil, "", "")}})
	n := night{profiles: []e2e.Profile{claudeProfile("1.0.1", "test", nil, "", "")},
		labels: map[string]string{"global.placement": "Global mode: every session placed in its project"},
		history: []HistoryEntry{
			{Harness: "claude", Version: "1.0.1", Platform: "linux/amd64", Capability: "global.placement", Result: "not run", Why: "Terma setup failed"},
			{Harness: "claude", Version: "1.0.1", Platform: "darwin/arm64", Capability: "global.placement", Result: "pass"},
		}}
	if news := run(n); len(news) != 0 {
		t.Fatalf("setup failed but announced %+v", news)
	}
	n.history[0].RunID = 707
	n.history[0].Result, n.history[0].Why = "fail", "Sessions outside a repository reached the wrong project"
	news := run(n)
	if len(news) != 1 {
		t.Fatalf("expected one verified failure, got %+v", news)
	}
	s := news[0].Slack.Blocks[1].Text.Text
	if s := string(marshalPlain(news[0].Slack)); !strings.Contains(s, "https://github.com/org/cli/actions/runs/707") || strings.Contains(s, "runs/808") {
		t.Error("missing the failing run link")
	}
	for _, want := range []string{"Linux", n.history[0].Why, "1 of 2"} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in %s", want, s)
		}
	}
}
