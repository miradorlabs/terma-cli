package main

import (
	"path/filepath"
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

func TestBuildThatFailedToInstallIsNotBroken(t *testing.T) {
	t.Setenv("TERMA_REFERENCE_MAX_ATTEMPTS", "")
	dir := t.TempDir()
	run := releasePublisher(t, dir)
	run(night{attempted: []buildID{{"copilot", "1.0.118"}}})
	missing := night{attempted: []buildID{{"copilot", "1.0.119"}}}
	for attempt := 1; attempt < 4; attempt++ {
		if news := run(missing); len(news) != 0 {
			t.Fatalf("attempt %d announced %+v", attempt, news)
		}
		var s Snapshot
		if err := readJSON(filepath.Join(dir, "copilot", "versions", "1.0.119.json"), &s); err != nil {
			t.Fatal(err)
		}
		if !s.Capture.Partial || s.Capture.Attempts != attempt || s.Capture.AnnouncedAt != nil {
			t.Fatalf("attempt %d published %+v", attempt, s.Capture)
		}
	}
	news := run(missing)
	if len(news) != 1 || news[0].Version != "1.0.119" {
		t.Fatalf("announced %+v", news)
	}
	a := news[0]
	if a.Support != "untested" || !a.Partial || len(a.Failed) != 0 || a.Completed {
		t.Errorf("a build that installed nothing: %+v", a)
	}
	v := teamVerdict(a)
	if strings.Contains(v, "Broken") || !strings.Contains(v, "Not tested with terma") || !strings.Contains(v, "4 attempts") || strings.Contains(v, "tried again") {
		t.Errorf("verdict = %q", v)
	}
	if news := run(missing); len(news) > 0 {
		t.Errorf("another attempt announced %+v", news)
	}
}

func TestDeferredReleaseRecovers(t *testing.T) {
	run := releasePublisher(t, t.TempDir())
	run(night{attempted: []buildID{{"claude", "1.0.0"}}})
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
	if news := attempt("26.1212.42035"); len(news) != 1 || news[0].Version != "26.1212.42035" || !strings.Contains(teamVerdict(news[0]), "2 attempts") {
		t.Errorf("final alert %+v", news)
	}
}

func TestDeferredReleaseReportsConfirmedFailureImmediately(t *testing.T) {
	run := releasePublisher(t, t.TempDir())
	run(night{attempted: []buildID{{"claude", "1.0.0"}}})
	retry := night{attempted: []buildID{{"claude", "1.0.1"}}}
	if news := run(retry); len(news) != 0 {
		t.Fatalf("first attempt announced %+v", news)
	}
	retry.history = []HistoryEntry{{Harness: "claude", Version: "1.0.1", Capability: "relay.telemetry", Result: "fail"}}
	news := run(retry)
	if len(news) != 1 || news[0].Support != "unsupported" || !news[0].Partial || news[0].Completed || news[0].FinalAttempt != 0 {
		t.Fatalf("confirmed failure %+v", news)
	}
	if news := run(retry); len(news) != 0 {
		t.Errorf("announced again %+v", news)
	}
}

func TestNewReleaseDisplacesPendingFinalAttemptInSameRun(t *testing.T) {
	t.Setenv("TERMA_REFERENCE_MAX", "1")
	t.Setenv("TERMA_REFERENCE_MAX_ATTEMPTS", "2")
	run := releasePublisher(t, t.TempDir())
	run(night{attempted: []buildID{{"claude", "1.0.0"}}})
	older := buildID{"claude", "1.0.1"}
	newer := buildID{"claude", "1.0.2"}
	run(night{attempted: []buildID{older}})
	if news := run(night{attempted: []buildID{older, newer}}); len(news) != 0 {
		t.Fatalf("superseded release announced %+v", news)
	}
	if news := run(night{attempted: []buildID{newer}}); len(news) != 1 || news[0].Version != newer.version {
		t.Errorf("final alert %+v", news)
	}
}
