package copilot

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
)

const notifySession = "0b6f0d6e-1c2d-4e5f-8a9b-0c1d2e3f4a5b"

func promptTwice(t *testing.T, notify bool, seed string) []string {
	t.Helper()
	now := time.Now().UTC()
	root, stateDir := hookruntest.InitRepo(t), t.TempDir()
	st := hookruntest.NotifyingState(t, stateDir, root, now)
	if seed != "" {
		hookruntest.SeedInbox(t, stateDir, name, notifySession, seed, now)
	}
	var outs []string
	for range 2 {
		out := &bytes.Buffer{}
		payload, _ := json.Marshal(map[string]string{"session_id": notifySession, "cwd": root, "prompt": "hi"})
		env := hookrun.Env{StateDir: stateDir, Cwd: root, Account: hookruntest.NotifyAccount, Routing: hookrun.NewRouting("default", &st), Getenv: hookruntest.Getenv(notify), Now: now, Stdout: out, Stdin: bytes.NewReader(payload)}
		if err := prompt(context.Background(), env); err != nil {
			t.Fatal(err)
		}
		outs = append(outs, out.String())
	}
	return outs
}

func TestCopilotPromptAddsTheItemsOnce(t *testing.T) {
	outs := promptTwice(t, true, hookruntest.NotifyAccount)
	var got map[string]string
	if err := json.Unmarshal([]byte(outs[0]), &got); err != nil {
		t.Fatalf("%v: %q", err, outs[0])
	}
	c := got["additionalContext"]
	if len(got) != 1 || !strings.Contains(c, "### **:: Terma**") || !strings.Contains(c, "with the ask_user tool") ||
		!strings.Contains(c, "<terma_data>\nTerma items:\n- [SCORE] Session score 71 (was 55): State the goal first") {
		t.Errorf("printed %q", outs[0])
	}
	if outs[1] != "" {
		t.Errorf("printed again: %q", outs[1])
	}
}

func TestCopilotPromptPrintsNothingOffOrEmpty(t *testing.T) {
	for _, c := range []struct {
		name   string
		notify bool
		seed   string
	}{{"muted by TERMA_NOTIFICATIONS", false, hookruntest.NotifyAccount}, {"empty inbox", true, ""}} {
		t.Run(c.name, func(t *testing.T) {
			if outs := promptTwice(t, c.notify, c.seed); outs[0] != "" || outs[1] != "" {
				t.Errorf("printed %q", outs)
			}
		})
	}
}
