package copilot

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

func TestCopilotPassesTheMutePhraseThroughWithANote(t *testing.T) {
	now := time.Now().UTC()
	root, stateDir := hookruntest.InitRepo(t), t.TempDir()
	st := hookruntest.NotifyingState(t, stateDir, root, now)
	out := &bytes.Buffer{}
	payload, _ := json.Marshal(map[string]string{"session_id": notifySession, "cwd": root, "prompt": "terma off"})
	env := hookrun.Env{StateDir: stateDir, Cwd: root, Account: hookruntest.NotifyAccount, Routing: hookrun.NewRouting("default", &st), Now: now, Stdout: out, Stdin: bytes.NewReader(payload)}
	if err := prompt(context.Background(), env); err != nil {
		t.Fatal(err)
	}
	var got map[string]string
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("%v: %q", err, out.String())
	}
	if want := notifications.CommandNote("Terma notifications are off. If you ever want them back, type `terma on`."); len(got) != 1 || got["additionalContext"] != want {
		t.Errorf("printed %v, want the note %q", got, want)
	}
}
