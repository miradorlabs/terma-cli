package cli

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/relay/claim"
)

func TestSetupWithCursorAloneTurnsHooksOn(t *testing.T) {
	gateway := newFakeAuth(t)
	authSandbox(t, gateway)
	sandboxMachine(t)
	signInTo(t, gateway, orgA())
	out, err := runTerma(t, "setup", "--no-browser", "--harness", "cursor")
	if err != nil {
		t.Fatalf("setup: %v\n%s", err, out)
	}
	if !claim.Enabled(testApp.stateDir) {
		t.Fatalf("setup left no relay token, so every Cursor hook is off:\n%s", out)
	}
	c := testApp.newHookCommand()
	c.SetArgs([]string{"--user", "cursor-before-submit-prompt"})
	c.SetIn(strings.NewReader(`{"conversation_id":"conv-coach","generation_id":"gen-1","prompt":"terma coach","hook_event_name":"beforeSubmitPrompt"}`))
	var reply bytes.Buffer
	c.SetOut(&reply)
	c.SetErr(&bytes.Buffer{})
	if err := c.ExecuteContext(context.Background()); err != nil {
		t.Fatalf("terma hook cursor-before-submit-prompt: %v", err)
	}
	if strings.TrimSpace(reply.String()) == "" {
		t.Fatal("the installed Cursor prompt hook gave `terma coach` no reply")
	}
}
