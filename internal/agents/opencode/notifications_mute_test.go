package opencode

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
	"github.com/miradorlabs/terma-cli/internal/notifications"
)

func TestOpenCodePassesTheMutePhraseThroughWithANote(t *testing.T) {
	now := time.Now().UTC()
	root, stateDir := hookruntest.InitRepo(t), t.TempDir()
	st := hookruntest.NotifyingState(t, stateDir, root, now)
	hookruntest.SeedInbox(t, stateDir, name, "ses_1", hookruntest.NotifyAccount, now)
	out := &bytes.Buffer{}
	payload, _ := json.Marshal(map[string]string{"session_id": "ses_1", "cwd": root, "prompt": "terma off"})
	env := hookrun.Env{StateDir: stateDir, Cwd: root, Account: hookruntest.NotifyAccount, Routing: hookrun.NewRouting("default", &st), Now: now, Stdout: out, Stdin: bytes.NewReader(payload)}
	if err := (Agent{}).Events()[eventNotify](context.Background(), env); err != nil {
		t.Fatal(err)
	}
	if want := notifications.CommandNote("Terma notifications are off. If you ever want them back, type `terma on`."); out.String() != want {
		t.Errorf("printed %q, want %q", out.String(), want)
	}
}
