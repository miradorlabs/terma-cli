package relay

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/relay/claim"
)

type interruptedSignIn struct {
	testSignIn
	recovered atomic.Bool
	asked     atomic.Int32
}

func (s *interruptedSignIn) Token(ctx context.Context, account string) (string, error) {
	s.asked.Add(1)
	if !s.recovered.Load() {
		return "", errors.New("temporarily unavailable")
	}
	return s.testSignIn.Token(ctx, account)
}

func TestTelemetryWaitsOutAnUnavailableSignIn(t *testing.T) {
	t.Parallel()
	u := newSignInUpstream(t)
	signIn := &interruptedSignIn{testSignIn: testSignIn{account: accountA}}
	dir := t.TempDir()
	r := signedInRelay(t, u, signIn, dir)
	srv := httptest.NewServer(r.Handler())
	defer srv.Close()
	post(t, srv, "/v1/logs", oneLog("new"), "application/x-protobuf", token, false)
	waitFor(t, func() bool { return signIn.asked.Load() > 0 })
	for name, n := range r.Stats().Snapshot().Counters {
		if n != 0 && strings.HasPrefix(name, "dropped.") {
			t.Fatalf("%s = %d while the sign-in was only unavailable", name, n)
		}
	}
	rt := routeOf(accountA, claim.Claim{ProjectID: "p1"})
	if entries, _ := (outbox{dir: dir}).list(rt); len(entries) != 1 {
		t.Fatalf("the outbox holds %d parts, want the one that arrived", len(entries))
	}
	signIn.recovered.Store(true)
	r.sender(rt).poke()
	waitForCounters(t, r, func(c map[string]int) bool { return c["forwarded.logs"] == 1 })
}
