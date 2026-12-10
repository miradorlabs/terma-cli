package hookrun

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/gitx"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
	"github.com/miradorlabs/terma-cli/internal/sendas"
	"github.com/miradorlabs/terma-cli/internal/session"
	"github.com/miradorlabs/terma-cli/internal/trailer"
)

func TestPrepareCommitMsgConcurrentStampingAndExpiredExit(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	root := hookruntest.InitRepo(t)
	ctx := context.Background()
	now := time.Now()
	sp, err := hookruntest.OpenSpool(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	env := Env{
		StateDir: stateDir,
		Now:      now,
		Cwd:      root,
		Policy:   hookruntest.Admitting(root),
		Spool:    sp,
		Version:  "test",
	}
	r, err := env.Repo(ctx)
	if err != nil {
		t.Fatal(err)
	}
	expired := now.Add(-ManifestRetention - time.Hour)
	if err := r.Store.Touch(session.Session{ID: "old-sess", Tool: "claude-code"}, []string{"a.go"}, expired); err != nil {
		t.Fatal(err)
	}
	hookruntest.WriteFile(t, root, "a.go", "package a\n")
	if _, err := gitx.Git(ctx, root, "add", "a.go"); err != nil {
		t.Fatal(err)
	}
	msgPath := filepath.Join(t.TempDir(), "COMMIT_EDITMSG")
	if err := os.WriteFile(msgPath, []byte("feat: expired only\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	e := env
	e.Args = []string{msgPath, "message"}
	if err := PrepareCommitMsg(ctx, e); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(msgPath); strings.Contains(string(data), "Agent-Session-Id:") {
		t.Fatalf("expired manifest stamped message:\n%s", data)
	}

	if err := r.Store.Touch(session.Session{ID: "fresh-sess", Tool: "codex", ToolVersion: "1.0.0"}, []string{"a.go"}, now); err != nil {
		t.Fatal(err)
	}
	if err := PrepareCommitMsg(ctx, e); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(msgPath)
	trailers := trailer.Parse(string(data), "#")
	if len(trailers) != 1 || trailers[0].SessionID != "fresh-sess" || trailers[0].Tool != "codex/1.0.0" {
		t.Fatalf("stamped trailers = %+v, want fresh-sess codex/1.0.0", trailers)
	}
}

func TestLoadStampedManifestsAccountsAndOwners(t *testing.T) {
	t.Parallel()
	now := time.Now()
	store := session.Open(t.TempDir())
	store.Bind("aaaaaaaaaaaaaaaa")
	if err := store.Touch(session.Session{ID: "s1", Tool: "claude-code"}, []string{"shared.go", "one.go"}, now); err != nil {
		t.Fatal(err)
	}
	if err := store.Touch(session.Session{ID: "s2", Tool: "codex"}, []string{"shared.go", "two.go"}, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	corruptDir := filepath.Join(t.TempDir(), "corrupt")
	corruptStore := session.Open(corruptDir)
	corruptStore.Bind("aaaaaaaaaaaaaaaa")
	if err := corruptStore.Touch(session.Session{ID: "bad", Tool: "codex"}, []string{"x.go"}, now); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(corruptDir, "manifests", "codex", "bad.json"), []byte("{torn"), 0o600); err != nil {
		t.Fatal(err)
	}

	stamped := []trailer.Trailer{
		{SessionID: "s1", Tool: "claude-code/2.0"},
		{SessionID: "s2", Tool: "codex/1.0"},
		{SessionID: "missing", Tool: "codex"},
		{SessionID: "no-tool", Tool: ""},
	}
	owners, accounts := loadStampedManifests(Env{}, store, stamped)
	if got := owners["shared.go"]; got != (session.Key{Tool: "codex", ID: "s2"}) {
		t.Fatalf("shared.go owner = %+v, want later s2", got)
	}
	if got := owners["one.go"]; got != (session.Key{Tool: "claude-code", ID: "s1"}) {
		t.Fatalf("one.go owner = %+v, want s1", got)
	}
	if want := []string{"aaaaaaaaaaaaaaaa", "aaaaaaaaaaaaaaaa", "", ""}; !slices.Equal(accounts, want) {
		t.Fatalf("accounts = %q, want %q", accounts, want)
	}

	_, corruptAccounts := loadStampedManifests(Env{}, corruptStore, []trailer.Trailer{{SessionID: "bad", Tool: "codex"}})
	if want := []string{sendas.AccountUnreadable}; !slices.Equal(corruptAccounts, want) {
		t.Fatalf("corrupt accounts = %q, want %q", corruptAccounts, want)
	}
}
