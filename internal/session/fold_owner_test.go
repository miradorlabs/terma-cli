package session

import (
	"errors"
	"testing"
	"time"
)

const foldA, foldB = "aaaaaaaaaaaaaaaa", "bbbbbbbbbbbbbbbb"

func ownerlessDelta(t *testing.T, store *Store, sess Session, file string, at time.Time) {
	t.Helper()
	touched := newManifest(sess, foldA, at)
	touched.Files[file] = at
	if err := bound(store, foldA).writeDelta(touched); err != nil {
		t.Fatal(err)
	}
}

func claimPausedBeforeLink(t *testing.T, store *Store, k Key) func() error {
	t.Helper()
	b := bound(store, foldB)
	if o, err := b.owner(k); err != nil || o.claimed {
		t.Fatalf("B's claim read owner %+v, %v; want none", o, err)
	}
	if m, _, err := b.load(k); err != nil || m != nil {
		t.Fatalf("B's claim loaded %+v, %v; want no session", m, err)
	}
	return func() error { return b.link(k, foldB) }
}

func assertStaysWithA(t *testing.T, store *Store, sess Session, linkErr error, files ...string) {
	t.Helper()
	if got := bound(store, foldB).Accounts([]Key{sess.Key()}); got[0] != foldA {
		t.Errorf("account of %s after B's paused claim linked (%v): %q; want A", sess.ID, linkErr, got[0])
	}
	if err := bound(store, foldB).Touch(sess, []string{"b-added.go"}, time.Now()); !errors.Is(err, ErrAccountConflict) {
		t.Errorf("B's touch of %s after its paused claim linked (%v): %v; want ErrAccountConflict", sess.ID, linkErr, err)
	}
	ms, err := store.Manifests()
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range ms {
		if m.Key() != sess.Key() {
			continue
		}
		for _, f := range files {
			if m.Account != foldA || m.Files[f].IsZero() {
				t.Errorf("manifest %+v; want %s under A", m, f)
			}
		}
		if _, leaked := m.Files["b-added.go"]; leaked {
			t.Errorf("manifest %+v; B's file landed in A's session", m)
		}
		return
	}
	t.Errorf("manifests %+v; want %s", ms, sess.ID)
}

func TestConsumeClaimsTheOwnerOfAFoldedDelta(t *testing.T) {
	t.Parallel()
	store := Open(t.TempDir())
	sess := Session{ID: "s1", Tool: "codex"}
	linkB := claimPausedBeforeLink(t, store, sess.Key())
	ownerlessDelta(t, store, sess, "secret-a.go", time.Now())
	if err := bound(store, foldA).Consume(sess.Key(), []string{"unrelated.go"}); err != nil {
		t.Fatal(err)
	}
	assertStaysWithA(t, store, sess, linkB(), "secret-a.go")
}

func TestMergeClaimsTheOwnerOfAFoldedDelta(t *testing.T) {
	t.Parallel()
	store := Open(t.TempDir())
	now := time.Now()
	child := Session{ID: "child", Tool: "cursor"}
	parent := Session{ID: "parent", Tool: "cursor"}
	if err := bound(store, foldA).Touch(child, []string{"child.go"}, now); err != nil {
		t.Fatal(err)
	}
	linkB := claimPausedBeforeLink(t, store, parent.Key())
	ownerlessDelta(t, store, parent, "secret-a.go", now)
	if _, err := bound(store, foldA).Merge(child.ID, parent, now); err != nil {
		t.Fatal(err)
	}
	assertStaysWithA(t, store, parent, linkB(), "secret-a.go", "child.go")
}
