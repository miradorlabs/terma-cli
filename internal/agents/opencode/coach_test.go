package opencode

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/coach"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
)

func TestOpenCodeNotifyCarriesTheCoachOncePerSession(t *testing.T) {
	dir := t.TempDir()
	hookruntest.CoachOn(t, dir)
	run := func(getenv func(string) string) string {
		out := &bytes.Buffer{}
		env := hookrun.Env{StateDir: dir, Cwd: t.TempDir(), Getenv: getenv, Now: time.Now(), Stdout: out, Stdin: strings.NewReader(`{"session_id":"ses_1"}`)}
		if err := notify(context.Background(), env); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	on := func(string) string { return "" }
	off := func(k string) string {
		if k == coach.OffEnv {
			return "off"
		}
		return ""
	}
	if got := run(off); got != "" {
		t.Fatalf("coach off = %q", got)
	}
	if got := run(on); !strings.Contains(got, "Terma coach v4 is on") {
		t.Fatalf("first = %q", got)
	}
	if got := run(on); got != "" {
		t.Fatalf("second = %q", got)
	}
}
