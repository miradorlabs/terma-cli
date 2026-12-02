package main

import (
	"strings"
	"testing"
	"time"
)

func TestBuildThatFailedToInstallIsNotBroken(t *testing.T) {
	dir := t.TempDir()
	opt := options{site: "https://terma.ai"}
	if _, err := publish(dir, night{now: time.Now(), attempted: []buildID{{"copilot", "1.0.118"}}}, opt); err != nil {
		t.Fatal(err)
	}
	news, err := publish(dir, night{now: time.Now(), attempted: []buildID{{"copilot", "1.0.119"}}}, opt)
	if err != nil || len(news) != 1 || news[0].Version != "1.0.119" {
		t.Fatalf("announced %+v (%v)", news, err)
	}
	a := news[0]
	if a.Support != "untested" || !a.Partial || len(a.Failed) != 0 {
		t.Errorf("a build that installed nothing: support %q, partial %v, failed %v; want untested, partial, none failed", a.Support, a.Partial, a.Failed)
	}
	v := teamVerdict(a)
	if strings.Contains(v, "Broken") || !strings.Contains(v, "Not tested with terma") || !strings.Contains(v, "tried again") {
		t.Errorf("verdict = %q", v)
	}
}
