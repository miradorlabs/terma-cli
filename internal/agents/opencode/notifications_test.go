package opencode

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

func notifyOnce(t *testing.T, notify bool, seed string) []string {
	t.Helper()
	now := time.Now().UTC()
	root, stateDir := hookruntest.InitRepo(t), t.TempDir()
	st := hookruntest.NotifyingState(t, stateDir, root, now)
	if seed != "" {
		hookruntest.SeedInbox(t, stateDir, name, "ses_1", seed, now)
	}
	var outs []string
	for range 2 {
		out := &bytes.Buffer{}
		payload, _ := json.Marshal(map[string]string{"session_id": "ses_1", "cwd": root})
		env := hookrun.Env{StateDir: stateDir, Cwd: root, Account: hookruntest.NotifyAccount, Routing: hookrun.NewRouting("default", &st), Getenv: hookruntest.Getenv(notify), Now: now, Stdout: out, Stdin: bytes.NewReader(payload)}
		if err := (Agent{}).Events()[eventNotify](context.Background(), env); err != nil {
			t.Fatal(err)
		}
		outs = append(outs, out.String())
	}
	return outs
}

func TestOpenCodeNotifyPrintsTheItemsOnce(t *testing.T) {
	outs := notifyOnce(t, true, hookruntest.NotifyAccount)
	if !strings.Contains(outs[0], "### **:: Terma**") || !strings.Contains(outs[0], "with the question tool") ||
		!strings.Contains(outs[0], "<terma_data>\nTerma items:\n- [SCORE] Session score 71 (was 55): State the goal first") {
		t.Errorf("first prompt printed %q", outs[0])
	}
	if outs[1] != "" {
		t.Errorf("printed again: %q", outs[1])
	}
}

func TestOpenCodeNotifyPrintsNothingOffOrEmpty(t *testing.T) {
	for _, c := range []struct {
		name   string
		notify bool
		seed   string
	}{{"muted by TERMA_NOTIFICATIONS", false, hookruntest.NotifyAccount}, {"empty inbox", true, ""}} {
		t.Run(c.name, func(t *testing.T) {
			if outs := notifyOnce(t, c.notify, c.seed); outs[0] != "" || outs[1] != "" {
				t.Errorf("printed %q", outs)
			}
		})
	}
}
