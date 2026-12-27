package cli

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

type waitingFlushes struct {
	t       *testing.T
	stop    func()
	places  int
	waiting []<-chan struct{}
}

func waitingPlaces() int {
	places, _ := filepath.Glob(filepath.Join(testApp.stateDir, spool.Dir, "next-*.lock"))
	return len(places)
}

func holdFlushes(t *testing.T, s *spool.Spool) *waitingFlushes {
	t.Helper()
	stop, err := s.TakeTurn(t.Context(), "the flush that is running")
	if err != nil || stop == nil {
		t.Fatalf("no turn on a free spool: %v", err)
	}
	return &waitingFlushes{t: t, stop: stop, places: waitingPlaces()}
}

func (w *waitingFlushes) start() <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		testApp.flushInBackground(w.t.Context())
	}()
	return done
}

func (w *waitingFlushes) add(n int) {
	w.t.Helper()
	for range n {
		w.waiting = append(w.waiting, w.start())
	}
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
		if waitingPlaces() == w.places+len(w.waiting) {
			return
		}
		if time.Now().After(deadline) {
			w.t.Fatalf("%d flushes do not each have a new place", len(w.waiting))
		}
	}
}

func (w *waitingFlushes) ends(what string, done <-chan struct{}) {
	w.t.Helper()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		w.t.Fatalf("%s is still running", what)
	}
}

func (w *waitingFlushes) release() {
	w.t.Helper()
	w.stop()
	for _, done := range w.waiting {
		w.ends("a flush that waited", done)
	}
}

func deliveredAs(t *testing.T, ingest *recordingIngest, s *spool.Spool, user string) {
	t.Helper()
	if got := ingest.take(); len(got) != 1 || got[0].auth != "Bearer "+fakeUserToken(user) {
		t.Fatalf("delivered %+v, want one request signed in as %s", got, user)
	}
	if n, _, err := s.Pending(); err != nil || n != 0 {
		t.Fatalf("%d events stranded: %v", n, err)
	}
}

func TestABackgroundFlushDeliversForTheOnesThatLeft(t *testing.T) {
	_, ingest := pairingSandbox(t)
	s := spoolForTest(t)
	w := holdFlushes(t, s)
	w.add(2)
	appendEvent(t, s, acmeWeb, time.Now())
	w.ends("a flush behind the ones waiting", w.start())
	file, err := config.LoadFile(testApp.dir)
	if err != nil {
		t.Fatal(err)
	}
	file.ActiveProfile = "other"
	if err := config.SaveFile(testApp.dir, file); err != nil {
		t.Fatal(err)
	}
	w.release()
	deliveredAs(t, ingest, s, "u-1")
}

func TestAWaitingFlushNeverSendsForTheNextSignIn(t *testing.T) {
	f, ingest := pairingSandbox(t)
	s := spoolForTest(t)
	w := holdFlushes(t, s)
	w.add(2)

	next := storedSessionOf(f, "u-2")
	if err := saveSignIn(testApp.dir, next); err != nil {
		t.Fatal(err)
	}
	st, _, err := routing.Load(testApp.stateDir, config.DefaultProfile)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := routing.Replace(testApp.stateDir, config.DefaultProfile, nil, next.Account(), func(s *routing.State) error {
		_, err := s.Select(st.Projects[0])
		return err
	}); err != nil {
		t.Fatal(err)
	}
	appendEvent(t, s, acmeWeb, time.Now())
	w.release()
	if got := ingest.take(); len(got) != 0 {
		t.Fatalf("a flush started under the last sign-in sent %+v", got)
	}

	w = holdFlushes(t, s)
	w.add(1)
	w.release()
	deliveredAs(t, ingest, s, "u-2")
}
