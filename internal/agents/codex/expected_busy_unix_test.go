//go:build unix

package codex

import (
	"path/filepath"
	"slices"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/flock"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
	"github.com/miradorlabs/terma-cli/internal/session"
)

func TestABusyStoreKeepsTheExpectedCallForTheNextStop(t *testing.T) {
	c := newCodexCall(t)
	hookruntest.WriteFile(t, c.root, "f.txt", "base\n")
	c.git("add", "f.txt")
	c.git("commit", "-qm", "base")
	env := c.env("")
	r, err := env.Repo(c.ctx)
	if err != nil {
		t.Fatal(err)
	}
	sess := session.Session{ID: codexCallSession, Tool: codexTool}
	expect(env, r, sess, nil, env.Expect(r, sess, []string{filepath.Join(c.root, "f.txt")}))
	pending := filepath.Join(c.stateDir, codexExpectedDir, "*.json")
	claimed := func() bool {
		manifests, err := r.Store.Manifests()
		if err != nil {
			t.Fatal(err)
		}
		return slices.ContainsFunc(manifests, func(m session.Manifest) bool {
			_, ok := m.Files["f.txt"]
			return m.Key() == sess.Key() && ok
		})
	}
	if !claimed() {
		t.Fatal("the expected call did not claim f.txt")
	}

	release, err := flock.Lock(c.ctx, filepath.Join(c.root, ".git", "terma", "store.lock"))
	if err != nil {
		t.Fatal(err)
	}
	settleExpected(env, r, codexCallSession)
	release()
	if left, _ := filepath.Glob(pending); len(left) != 1 || !claimed() {
		t.Fatalf("a stop that could not lock the store dropped the expected call: %d left, f.txt claimed %v", len(left), claimed())
	}

	settleExpected(env, r, codexCallSession)
	if left, _ := filepath.Glob(pending); len(left) != 0 || claimed() {
		t.Fatalf("the next stop did not settle the untouched file: %d left, f.txt claimed %v", len(left), claimed())
	}
}
