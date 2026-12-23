package api

import (
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"slices"
	"strconv"
	"testing"
	"testing/synctest"
	"time"

	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/config"
)

type delayedAnswer struct {
	status  int
	body    string
	seconds int
	asDate  bool
}

const supersededBody = `{"error":{"code":"ABORTED","reason":"REFRESH_SUPERSEDED","message":"another refresh is under way"}}`

type delayingTransport struct {
	srv     *rotationServer
	answer  *delayedAnswer
	offline bool
	paths   []string
	at      []time.Time
}

func (d *delayingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	d.paths, d.at = append(d.paths, r.URL.Path), append(d.at, time.Now())
	if d.offline {
		return nil, &net.OpError{Op: "dial", Err: errors.New("network is unreachable")}
	}
	if d.answer == nil {
		return (&faultyTransport{srv: d.srv}).RoundTrip(r)
	}
	httptrace.ContextClientTrace(r.Context()).GotConn(httptrace.GotConnInfo{})
	if _, err := io.ReadAll(r.Body); err != nil {
		return nil, err
	}
	a := httptest.NewRecorder()
	if d.answer.asDate {
		a.Header().Set("Retry-After", time.Now().Add(time.Duration(d.answer.seconds)*time.Second).UTC().Format(http.TimeFormat))
	} else if d.answer.seconds > 0 {
		a.Header().Set("Retry-After", strconv.Itoa(d.answer.seconds))
	}
	a.WriteHeader(d.answer.status)
	_, _ = a.WriteString(d.answer.body)
	return a.Result(), nil
}

func freshPair() *auth.Credential {
	cred := expiredPair()
	cred.ExpiresAt = time.Now().Add(24 * time.Hour)
	return cred
}

func TestARefusedTokenIsNotHandedOutAgainUntilItIsReplaced(t *testing.T) {
	for name, d := range map[string]*delayingTransport{
		"offline":                   {offline: true},
		"503":                       {answer: &delayedAnswer{status: 503}},
		"503 with a delay":          {answer: &delayedAnswer{status: 503, seconds: 420}},
		"429":                       {answer: &delayedAnswer{status: 429}},
		"429 with a delay":          {answer: &delayedAnswer{status: 429, seconds: 420}},
		"bare 401":                  {answer: &delayedAnswer{status: 401}},
		"bare 401 with a delay":     {answer: &delayedAnswer{status: 401, seconds: 420}},
		"superseded":                {answer: &delayedAnswer{status: 409, body: supersededBody}},
		"superseded with a delay":   {answer: &delayedAnswer{status: 409, body: supersededBody, seconds: 420}},
		"a 404 from an old gateway": {answer: &delayedAnswer{status: 404}},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				d.srv = newRotationServer()
				c := startProcess(t, signedInDir(t, freshPair()), d)
				if err := c.RefreshRefused(t.Context(), TokenSHA256("access-0")); err == nil {
					t.Fatal("the refresh succeeded")
				}
				for range 3 {
					err := c.Refresh(t.Context())
					if err == nil || errors.Is(err, auth.ErrNotLoggedIn) {
						t.Fatalf("Refresh = %v with a refused token held, want an error that keeps the sign-in", err)
					}
					if d.answer == nil || d.answer.status != 404 {
						if !RenewalRetryable(err) {
							t.Fatalf("%v does not read as worth retrying", err)
						}
					}
				}
				d.offline, d.answer = false, nil
				time.Sleep(maxServerPause)
				if err := c.Refresh(t.Context()); err != nil {
					t.Fatal(err)
				}
				requireRecovered(t, d.srv, c)
				sent := len(d.paths)
				if err := c.Refresh(t.Context()); err != nil || len(d.paths) != sent {
					t.Fatalf("Refresh = %v after %d more requests, want the replacement used as it is", err, len(d.paths)-sent)
				}
			})
		})
	}
}

func TestARefusedTokenIsForgottenOnceTheStoredSignInMovesOn(t *testing.T) {
	refusedAndPaused := func(t *testing.T) (*Client, *delayingTransport) {
		d := &delayingTransport{srv: newRotationServer(), answer: &delayedAnswer{status: 503, seconds: 420}}
		c := startProcess(t, signedInDir(t, freshPair()), d)
		requireUnavailable(t, c.RefreshRefused(t.Context(), TokenSHA256("access-0")))
		return c, d
	}
	t.Run("another process replaced it", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			c, d := refusedAndPaused(t)
			peer := storedPair(t, c)
			peer.AccessToken, peer.RefreshToken, peer.RefreshInDoubtSince = "access-peer", "refresh-peer", time.Time{}
			if err := auth.UpdateCredential(c.dir, config.DefaultProfile, peer); err != nil {
				t.Fatal(err)
			}
			if err := c.Refresh(t.Context()); err != nil || c.Credential().AccessToken != "access-peer" || len(d.paths) != 1 {
				t.Fatalf("Refresh = %v, holds %s after %d requests; want the peer's token and nothing sent", err, c.Credential().AccessToken, len(d.paths))
			}
		})
	})
	t.Run("signed out", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			c, _ := refusedAndPaused(t)
			if err := auth.DeleteCredential(c.dir, config.DefaultProfile); err != nil {
				t.Fatal(err)
			}
			if err := c.Refresh(t.Context()); !errors.Is(err, auth.ErrNotLoggedIn) {
				t.Fatalf("Refresh = %v, want signed out", err)
			}
		})
	})
	t.Run("retired", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			c, _ := refusedAndPaused(t)
			if err := auth.MarkRetired(c.dir, config.DefaultProfile, "session-test"); err != nil {
				t.Fatal(err)
			}
			if err := c.Refresh(t.Context()); !errors.Is(err, auth.ErrSignInRetired) {
				t.Fatalf("Refresh = %v, want retired", err)
			}
		})
	})
}

func TestARefreshThatWaitedBehindAFailedOneDoesNotSucceedOnAnExpiredToken(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := &delayingTransport{srv: newRotationServer(), offline: true}
		c := startProcess(t, signedInDir(t, expiredPair()), d)
		peer := storedPair(t, c)
		peer.AccessToken, peer.RefreshToken = "access-peer", "refresh-peer"
		if err := auth.UpdateCredential(c.dir, config.DefaultProfile, peer); err != nil {
			t.Fatal(err)
		}
		waiting := c.currentGen()
		expired := func(_, current *auth.Credential) bool { return current.Expired() }
		for range 2 {
			if err := c.refreshIfCurrent(t.Context(), waiting, expired); err == nil || errors.Is(err, auth.ErrNotLoggedIn) {
				t.Fatalf("a refresh that adopted an expired token = %v, want its failure", err)
			}
		}
	})
}

func TestARefreshThatWaitedDoesNotSucceedOnATokenRefusedMeanwhile(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := &delayingTransport{srv: newRotationServer()}
		c := startProcess(t, signedInDir(t, expiredPair()), d)
		waiting := c.currentGen()
		if err := c.Refresh(t.Context()); err != nil {
			t.Fatal(err)
		}
		d.answer = &delayedAnswer{status: 503, seconds: 420}
		requireUnavailable(t, c.RefreshRefused(t.Context(), TokenSHA256(c.Credential().AccessToken)))
		requireUnavailable(t, c.refreshIfCurrent(t.Context(), waiting, func(_, current *auth.Credential) bool { return c.needsRenewal(current) }))
	})
}

func TestNothingIsSentBeforeTheServersDelayIsOver(t *testing.T) {
	for _, tc := range []struct {
		name      string
		interrupt bool
		answer    delayedAnswer
		wait      time.Duration
		doubt     bool
		next      string
	}{
		{"429", false, delayedAnswer{status: 429, seconds: 420}, 420 * time.Second, false, tokenPath},
		{"bare 401", false, delayedAnswer{status: 401, seconds: 420}, 420 * time.Second, false, tokenPath},
		{"superseded", false, delayedAnswer{status: 409, body: supersededBody, seconds: 420}, 420 * time.Second, true, recoverPath},
		{"bare 401 on recovery", true, delayedAnswer{status: 401, seconds: 420}, 420 * time.Second, true, recoverPath},
		{"429 until a date", false, delayedAnswer{status: 429, seconds: 420, asDate: true}, 420 * time.Second, false, tokenPath},
		{"superseded until a date", false, delayedAnswer{status: 409, body: supersededBody, seconds: 420, asDate: true}, 420 * time.Second, true, recoverPath},
		{"429 capped", false, delayedAnswer{status: 429, seconds: 1 << 30}, time.Hour, false, tokenPath},
		{"503 capped", false, delayedAnswer{status: 503, seconds: 1 << 30}, time.Hour, true, recoverPath},
		{"bare 401 on recovery capped", true, delayedAnswer{status: 401, seconds: 1 << 30}, time.Hour, true, recoverPath},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				cred := expiredPair()
				if tc.interrupt {
					cred.RefreshInDoubtSince = time.Now().Add(-time.Hour)
				}
				d := &delayingTransport{srv: newRotationServer(), answer: &tc.answer}
				c := startProcess(t, signedInDir(t, cred), d)
				started := time.Now()
				if err := c.Refresh(t.Context()); err == nil || errors.Is(err, auth.ErrNotLoggedIn) {
					t.Fatalf("Refresh = %v, want an error that keeps the sign-in", err)
				}
				if got := storedPair(t, c); got.RefreshInDoubtSince.IsZero() == tc.doubt {
					t.Fatalf("in doubt since %v, want in doubt: %v", got.RefreshInDoubtSince, tc.doubt)
				}
				d.answer = nil
				time.Sleep(tc.wait - time.Millisecond - time.Since(started))
				requireUnavailable(t, c.Refresh(t.Context()))
				if len(d.paths) != 1 {
					t.Fatalf("sent %v before the delay was over", d.paths)
				}
				time.Sleep(time.Millisecond)
				if err := c.Refresh(t.Context()); err != nil {
					t.Fatal(err)
				}
				if len(d.paths) != 2 || d.paths[1] != tc.next {
					t.Fatalf("sent %v, want one more on %s", d.paths, tc.next)
				}
				requireRecovered(t, d.srv, c)
			})
		})
	}
}

func TestASupersededRefreshWaitsAShortDelayAndRetries(t *testing.T) {
	for _, seconds := range []int{0, 7} {
		t.Run(strconv.Itoa(seconds), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				d := &delayingTransport{answer: &delayedAnswer{status: 409, body: supersededBody, seconds: seconds}}
				c := startProcess(t, signedInDir(t, expiredPair()), d)
				requireUnavailable(t, c.Refresh(t.Context()))
				if !slices.Equal(d.paths, []string{tokenPath, tokenPath}) || d.at[1].Sub(d.at[0]) != time.Duration(seconds)*time.Second {
					t.Fatalf("sent %v at %v, want a second attempt %d s after the first", d.paths, d.at, seconds)
				}
			})
		})
	}
}
