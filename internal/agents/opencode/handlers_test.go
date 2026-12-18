package opencode

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/gitx"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

var (
	sessionStart = Agent{}.Events()["opencode-session-start"]
	sessionEnd   = Agent{}.Events()["opencode-session-end"]
	fileEdit     = Agent{}.Events()["opencode-file-edit"]
)

func TestOpenCodeSessionIsStampedOnItsCommit(t *testing.T) {
	t.Parallel()
	root := hookruntest.InitRepo(t)
	ctx := context.Background()
	sp, _ := hookruntest.OpenSpool(t.TempDir())
	env := func(stdin string, args ...string) hookrun.Env {
		return hookrun.Env{StateDir: t.TempDir(), Now: time.Now(), Cwd: root, Policy: hookruntest.Admitting(root), Args: args, Stdin: strings.NewReader(stdin), Spool: sp, Version: "test"}
	}

	if err := sessionStart(ctx, env(`{"session_id":"ses_abc123","cwd":`+jsonText(root)+`}`)); err != nil {
		t.Fatal(err)
	}
	hookruntest.WriteFile(t, root, "src/a.go", "package src\n")
	hookruntest.WriteFile(t, root, "src/b.go", "package src\n")
	if err := fileEdit(ctx, env(`{"session_id":"ses_abc123","cwd":`+jsonText(root)+`,"file":`+jsonText(filepath.Join(root, "src", "a.go"))+`,"tool":"edit"}`)); err != nil {
		t.Fatal(err)
	}
	if err := fileEdit(ctx, env(`{"session_id":"ses_abc123","cwd":`+jsonText(root)+`,"file":"src/b.go"}`)); err != nil {
		t.Fatal(err)
	}

	if _, err := gitx.Git(ctx, root, "add", "src"); err != nil {
		t.Fatal(err)
	}
	msgPath := filepath.Join(t.TempDir(), "COMMIT_EDITMSG")
	_ = os.WriteFile(msgPath, []byte("agent work\n"), 0o644)
	if err := hookrun.PrepareCommitMsg(ctx, env("", msgPath, "message")); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(msgPath)
	if !strings.Contains(string(data), "Agent-Session-Id: ses_abc123") || !strings.Contains(string(data), "Agent-Tool: opencode") {
		t.Fatalf("commit not stamped for OpenCode:\n%s", data)
	}

	if err := sessionEnd(ctx, env(`{"session_id":"ses_abc123","cwd":`+jsonText(root)+`,"reason":"deleted"}`)); err != nil {
		t.Fatal(err)
	}
	events, _, _ := sp.Pending()
	if events < 4 {
		t.Fatalf("expected start, two file events and an end in the spool, got %d", events)
	}
}

func TestOpenCodeHandlersIgnoreBadInput(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, stdin := range []string{"", "not json", `{"cwd":"/x"}`, `{"session_id":"../../etc"}`} {
		env := hookrun.Env{StateDir: t.TempDir(), Cwd: t.TempDir(), Stdin: strings.NewReader(stdin)}
		if err := sessionStart(ctx, env); err != nil {
			t.Errorf("start(%q) = %v", stdin, err)
		}
		if err := fileEdit(ctx, env); err != nil {
			t.Errorf("edit(%q) = %v", stdin, err)
		}
		if err := sessionEnd(ctx, env); err != nil {
			t.Errorf("end(%q) = %v", stdin, err)
		}
	}
}

func TestOpenCodeChildSessionNamesItsParent(t *testing.T) {
	t.Parallel()
	root := hookruntest.InitRepo(t)
	ctx := context.Background()
	sp, _ := hookruntest.OpenSpool(t.TempDir())
	env := func(stdin string) hookrun.Env {
		return hookrun.Env{StateDir: t.TempDir(), Now: time.Now(), Cwd: root, Policy: hookruntest.Admitting(root), Stdin: strings.NewReader(stdin), Spool: sp, Version: "test"}
	}
	if err := sessionStart(ctx, env(`{"session_id":"ses_child","cwd":`+jsonText(root)+`,"parent_session_id":"ses_parent"}`)); err != nil {
		t.Fatal(err)
	}
	if err := sessionStart(ctx, env(`{"session_id":"ses_root","cwd":`+jsonText(root)+`}`)); err != nil {
		t.Fatal(err)
	}
	if err := sessionStart(ctx, env(`{"session_id":"ses_odd","cwd":`+jsonText(root)+`,"parent_session_id":"../etc"}`)); err != nil {
		t.Fatal(err)
	}
	events := hookruntest.Spooled(t, sp)
	if len(events) != 3 || events[0].Attrs[semconv.TermaSessionParentIDKey] != "ses_parent" {
		t.Fatalf("events: %+v", events)
	}
	for _, e := range events[1:] {
		if _, ok := e.Attrs[semconv.TermaSessionParentIDKey]; ok {
			t.Fatalf("%s reports a parent: %v", e.SessionID, e.Attrs)
		}
	}
}

func TestOpenCodeChildSessionNeverBecomesTheActiveOne(t *testing.T) {
	t.Parallel()
	root := hookruntest.InitRepo(t)
	ctx := context.Background()
	sp, _ := hookruntest.OpenSpool(t.TempDir())
	env := func(stdin string, args ...string) hookrun.Env {
		return hookrun.Env{StateDir: t.TempDir(), Now: time.Now(), Cwd: root, Policy: hookruntest.Admitting(root), Args: args, Stdin: strings.NewReader(stdin), Spool: sp, Version: "test"}
	}
	if err := sessionStart(ctx, env(`{"session_id":"ses_person","cwd":`+jsonText(root)+`}`)); err != nil {
		t.Fatal(err)
	}
	if err := sessionStart(ctx, env(`{"session_id":"ses_child","cwd":`+jsonText(root)+`,"parent_session_id":"ses_person"}`)); err != nil {
		t.Fatal(err)
	}
	active, _ := hookruntest.Store(t, root).Active(time.Now(), 0)
	if active == nil || active.ID != "ses_person" {
		t.Fatalf("active session = %+v, want the person's", active)
	}
	events := hookruntest.Lifecycle(hookruntest.Spooled(t, sp))
	if len(events) != 2 || events[1].SessionID != "ses_child" || events[1].Attrs[semconv.TermaSessionParentIDKey] != "ses_person" {
		t.Fatalf("events: %+v", events)
	}
}

func jsonText(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
