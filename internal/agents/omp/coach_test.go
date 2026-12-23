package omp

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
)

const ompCore = "Terma coach v10 is observing"

func ompCoachRun(t *testing.T, dir string, h func(context.Context, hookrun.Env) error, payload string) string {
	t.Helper()
	out := &bytes.Buffer{}
	env := hookrun.Env{StateDir: dir, Cwd: t.TempDir(), Getenv: func(string) string { return "" }, Now: time.Now(), Stdout: out, Stdin: strings.NewReader(payload)}
	if err := h(context.Background(), env); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

func TestOMPCoachDeliversTheCoreOnceAndAgainAfterCompaction(t *testing.T) {
	dir := t.TempDir()
	hookruntest.CoachOn(t, dir)
	prompt := func() string { return ompCoachRun(t, dir, promptNotifications, `{"session_id":"s1"}`) }
	if got := prompt(); !strings.Contains(got, ompCore) {
		t.Fatalf("first = %q", got)
	}
	if got := prompt(); got != "" {
		t.Fatalf("second = %q", got)
	}
	ompCoachRun(t, dir, compaction, `{"session_id":"s1"}`)
	if got := prompt(); !strings.Contains(got, ompCore) {
		t.Fatalf("after compaction = %q", got)
	}
	if got := prompt(); got != "" {
		t.Fatalf("after re-delivery = %q", got)
	}
}

func TestOMPCoachOffDeliversNothing(t *testing.T) {
	dir := t.TempDir()
	if got := ompCoachRun(t, dir, promptNotifications, `{"session_id":"s1"}`); got != "" {
		t.Fatalf("coach never turned on: %q", got)
	}
	hookruntest.CoachOn(t, dir)
	if got := ompCoachRun(t, dir, promptCommand, `{"text":"terma coach off","session_id":"s1"}`); got == "" {
		t.Fatal("terma coach off was not answered")
	}
	if got := ompCoachRun(t, dir, promptNotifications, `{"session_id":"s1"}`); got != "" {
		t.Fatalf("coach off: %q", got)
	}
}

func TestOMPGuideReachesAnOpenSession(t *testing.T) {
	for _, event := range []string{eventNotify, eventCoachTool} {
		t.Run(event, func(t *testing.T) {
			dir := t.TempDir()
			hookruntest.GuideReachesAnOpenSession(t, dir, func() string {
				return ompCoachRun(t, dir, (Agent{}).Events()[event], `{"session_id":"s1"}`)
			})
		})
	}
}
