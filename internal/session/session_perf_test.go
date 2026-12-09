package session

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestValidIDParityAndBoundaries(t *testing.T) {
	t.Parallel()
	ref := regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
	wantRef := func(s string) bool {
		return s != "" && len(s) <= maxIDLen && ref.MatchString(s) && !strings.HasPrefix(s, ".")
	}
	samples := []string{
		"",
		"a",
		"Z",
		"0",
		".",
		"..",
		".hidden",
		"a.b_c-d",
		strings.Repeat("a", maxIDLen),
		strings.Repeat("a", maxIDLen+1),
		strings.Repeat("9", maxIDLen-1) + ".",
		"a/b",
		`a\b`,
		"a:b",
		"a b",
		"a\nb",
		"a\rb",
		"a\x00b",
		"café",
		"セッション",
		"a\u0080b",
	}
	for b := range 256 {
		samples = append(samples, string([]byte{byte(b)}))
		samples = append(samples, "a"+string([]byte{byte(b)})+"z")
	}
	for _, s := range samples {
		if got, want := ValidID(s), wantRef(s); got != want {
			t.Errorf("ValidID(%q) = %v, want %v", s, got, want)
		}
	}
}

func TestOwnsFailClosed(t *testing.T) {
	t.Parallel()
	now := time.Now()
	sess := Session{ID: "sess-1", Tool: "codex"}

	t.Run("missing file", func(t *testing.T) {
		t.Parallel()
		store := bound(Open(t.TempDir()), foldA)
		if !store.Owns(sess.Key()) {
			t.Fatal("Owns(missing) = false, want true")
		}
	})

	t.Run("corrupt JSON fails closed", func(t *testing.T) {
		t.Parallel()
		store := bound(Open(t.TempDir()), foldA)
		if err := store.Touch(sess, []string{"a.go"}, now); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(store.manifestPath(sess.Key()), []byte(`{"account":"`+foldA+`","files":{broken`), 0o600); err != nil {
			t.Fatal(err)
		}
		if store.Owns(sess.Key()) {
			t.Fatal("Owns(corrupt) = true, want false")
		}
	})

	t.Run("valid JSON with invalid file timestamp fails closed", func(t *testing.T) {
		t.Parallel()
		store := bound(Open(t.TempDir()), foldA)
		if err := store.Touch(sess, []string{"a.go"}, now); err != nil {
			t.Fatal(err)
		}
		body := fmt.Sprintf(`{"session_id":"sess-1","tool":"codex","account":%q,"files":{"a.go":"not-a-timestamp"}}`, foldA)
		if err := os.WriteFile(store.manifestPath(sess.Key()), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if store.Owns(sess.Key()) {
			t.Fatal("Owns(invalid file timestamp) = true, want false")
		}
	})

	t.Run("conflicting account in manifest fails closed even when owner matches", func(t *testing.T) {
		t.Parallel()
		store := bound(Open(t.TempDir()), foldA)
		if err := store.Touch(sess, []string{"a.go"}, now); err != nil {
			t.Fatal(err)
		}
		body := fmt.Sprintf(`{"session_id":"sess-1","tool":"codex","account":%q,"files":{"a.go":"2026-01-01T00:00:00Z"}}`, foldB)
		if err := os.WriteFile(store.manifestPath(sess.Key()), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if store.Owns(sess.Key()) {
			t.Fatal("Owns(conflicting manifest) = true, want false")
		}
	})

	t.Run("matching account with large file map succeeds", func(t *testing.T) {
		t.Parallel()
		store := bound(Open(t.TempDir()), foldA)
		files := make([]string, 200)
		for i := range files {
			files[i] = fmt.Sprintf("pkg/file%03d.go", i)
		}
		if err := store.Touch(sess, files, now); err != nil {
			t.Fatal(err)
		}
		if !store.Owns(sess.Key()) {
			t.Fatal("Owns(matching) = false, want true")
		}
		if bound(store, foldB).Owns(sess.Key()) {
			t.Fatal("other account Owns(matching) = true, want false")
		}
	})

	t.Run("invalid key", func(t *testing.T) {
		t.Parallel()
		store := bound(Open(t.TempDir()), foldA)
		if store.Owns(Key{Tool: "codex", ID: "../escape"}) {
			t.Fatal("Owns(invalid) = true, want false")
		}
	})
}

func TestHasManifestsSinceAndLoadKey(t *testing.T) {
	t.Parallel()
	now := time.Now()
	cutoff := now.Add(-14 * 24 * time.Hour)
	store := bound(Open(t.TempDir()), foldA)
	if store.HasManifestsSince(cutoff) {
		t.Fatal("HasManifestsSince() = true on empty store, want false")
	}

	toolDir := filepath.Join(store.dir, manifestsDir, "claude-code")
	if err := os.MkdirAll(toolDir, dirMode); err != nil {
		t.Fatal(err)
	}
	if store.HasManifestsSince(cutoff) {
		t.Fatal("HasManifestsSince() = true on empty tool dir, want false")
	}
	if err := os.WriteFile(filepath.Join(toolDir, "only.owner"), []byte(`"aaaaaaaaaaaaaaaa"`), fileMode); err != nil {
		t.Fatal(err)
	}
	if store.HasManifestsSince(cutoff) {
		t.Fatal("HasManifestsSince() = true with only .owner file, want false")
	}

	oldSess := Session{ID: "sess-old", Tool: "claude-code"}
	oldTime := now.Add(-15 * 24 * time.Hour)
	if err := store.Touch(oldSess, []string{"old.go"}, oldTime); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(store.manifestPath(oldSess.Key()), oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	if store.HasManifestsSince(cutoff) {
		t.Fatal("HasManifestsSince() = true when only expired manifest exists, want false")
	}
	if !store.HasManifestsSince(time.Time{}) {
		t.Fatal("HasManifestsSince(zero) = false when manifest exists, want true")
	}

	sess := Session{ID: "sess-target", Tool: "claude-code", ToolVersion: "1.0\ninjected"}
	if err := store.Touch(sess, []string{"a.go"}, now); err != nil {
		t.Fatal(err)
	}
	if !store.HasManifestsSince(cutoff) {
		t.Fatal("HasManifestsSince() = false after fresh Touch, want true")
	}

	m, err := store.LoadKey(sess.Key())
	if err != nil || m == nil {
		t.Fatalf("LoadKey(valid) = (%+v, %v), want manifest", m, err)
	}
	if m.Account != foldA || m.Files["a.go"].IsZero() || m.ToolVersion != "" {
		t.Fatalf("LoadKey(valid) = %+v, want account %q, a.go, stripped ToolVersion", m, foldA)
	}

	if m, err := store.LoadKey(Key{Tool: "claude-code", ID: "missing"}); err != nil || m != nil {
		t.Fatalf("LoadKey(missing) = (%+v, %v), want (nil, nil)", m, err)
	}
	if m, err := store.LoadKey(Key{Tool: "claude-code", ID: "../bad"}); err != nil || m != nil {
		t.Fatalf("LoadKey(invalid) = (%+v, %v), want (nil, nil)", m, err)
	}

	mismatched := Key{Tool: "codex", ID: "planted"}
	writeRawManifest(t, store, "planted.json", `{"session_id":"other","tool":"codex","files":{"x.go":"2026-01-01T00:00:00Z"}}`)
	if m, err := store.LoadKey(mismatched); err == nil || m != nil {
		t.Fatalf("LoadKey(mismatched key) = (%+v, %v), want error", m, err)
	}

	corrupt := Key{Tool: "codex", ID: "corrupt"}
	writeRawManifest(t, store, "corrupt.json", `{broken`)
	if m, err := store.LoadKey(corrupt); err == nil || m != nil {
		t.Fatalf("LoadKey(corrupt) = (%+v, %v), want error", m, err)
	}
}

func TestLoadClaimedSingleLoadWhenOwnerClaimed(t *testing.T) {
	t.Parallel()
	now := time.Now()
	store := bound(Open(t.TempDir()), foldA)
	sess := Session{ID: "sess-claimed", Tool: "codex"}
	if err := store.Touch(sess, []string{"a.go", "b.go"}, now); err != nil {
		t.Fatal(err)
	}
	delta := newManifest(sess, foldA, now.Add(time.Second))
	delta.Files["c.go"] = now.Add(time.Second)
	if err := store.writeDelta(delta); err != nil {
		t.Fatal(err)
	}
	if err := store.Consume(sess.Key(), []string{"a.go"}); err != nil {
		t.Fatal(err)
	}
	m, err := store.LoadKey(sess.Key())
	if err != nil || m == nil {
		t.Fatalf("LoadKey after Consume: %+v, %v", m, err)
	}
	if !m.Files["a.go"].IsZero() || m.Files["b.go"].IsZero() || m.Files["c.go"].IsZero() {
		t.Fatalf("files after Consume = %+v, want b.go and folded c.go without a.go", m.Files)
	}
	if deltas, _ := filepath.Glob(filepath.Join(store.dir, manifestsDir, sess.Tool, sess.ID+deltaSep+"*"+deltaExt)); len(deltas) != 0 {
		t.Fatalf("deltas left after Consume: %v", deltas)
	}
}
