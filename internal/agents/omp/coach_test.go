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

func TestOMPCoachReinjectsAfterCompaction(t *testing.T) {
	dir := t.TempDir()
	hookruntest.CoachOn(t, dir)
	run := func(h func(context.Context, hookrun.Env) error) string {
		out := &bytes.Buffer{}
		env := hookrun.Env{StateDir: dir, Cwd: t.TempDir(), Getenv: func(string) string { return "" }, Now: time.Now(), Stdout: out, Stdin: strings.NewReader(`{"session_id":"s1"}`)}
		if err := h(context.Background(), env); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	if got := run(promptNotifications); !strings.Contains(got, "Terma coach v5 is on") {
		t.Fatalf("first = %q", got)
	}
	if got := run(promptNotifications); got != "" {
		t.Fatalf("second = %q", got)
	}
	run(compaction)
	if got := run(promptNotifications); !strings.Contains(got, "Terma coach v5 is on") {
		t.Fatalf("after compaction = %q", got)
	}
}
