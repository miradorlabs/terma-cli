//go:build unix

package session

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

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

	manifestPath := store.manifestPath(sess.Key())
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(manifestPath); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(manifestPath, 0o600); err != nil {
		t.Fatalf("mkfifo: %v", err)
	}

	writeOnce := func() error {
		f, err := os.OpenFile(manifestPath, os.O_WRONLY, 0)
		if err != nil {
			return err
		}
		_, werr := f.Write(raw)
		cerr := f.Close()
		if werr != nil {
			return werr
		}
		return cerr
	}

	writerErr := make(chan error, 1)
	go func() { writerErr <- writeOnce() }()

	type loadResult struct {
		m      *Manifest
		deltas []string
		err    error
	}
	done := make(chan loadResult, 1)
	go func() {
		m, deltas, err := store.loadClaimed(sess.Key())
		done <- loadResult{m, deltas, err}
	}()

	var res loadResult
	select {
	case res = <-done:
	case <-time.After(1 * time.Second):
		_ = writeOnce()
		<-done
		t.Fatal("loadClaimed read manifest a second time when owner was already claimed")
	}
	if err := <-writerErr; err != nil {
		t.Fatalf("fifo writer: %v", err)
	}
	if res.err != nil || res.m == nil {
		t.Fatalf("loadClaimed: (%+v, %v), want manifest", res.m, res.err)
	}
	if res.m.Files["a.go"].IsZero() || res.m.Files["b.go"].IsZero() || res.m.Files["c.go"].IsZero() {
		t.Fatalf("loadClaimed files = %+v, want a.go, b.go, c.go", res.m.Files)
	}
	if len(res.deltas) != 1 {
		t.Fatalf("loadClaimed deltas = %v, want 1", res.deltas)
	}

	if err := os.Remove(manifestPath); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manifestPath, raw, fileMode); err != nil {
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
