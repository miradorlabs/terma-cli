package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/config"
)

func requireRecovered(t *testing.T, srv *rotationServer, c *Client) {
	t.Helper()
	got := storedPair(t, c)
	if got.RefreshToken != srv.current || !got.RefreshInDoubtSince.IsZero() || c.Credential().RefreshToken != srv.current {
		t.Fatalf("stored %+v, want the server's %s with no doubt", got, srv.current)
	}
	if srv.reuses != 0 || srv.lateToOld != 0 {
		t.Fatalf("%d reuses, %d tokens in doubt sent to the refresh route past the budget", srv.reuses, srv.lateToOld)
	}
}

func requireUnavailable(t *testing.T, err error) {
	t.Helper()
	if !errors.Is(err, ErrSignInUnavailable) || errors.Is(err, auth.ErrNotLoggedIn) {
		t.Fatalf("err = %v, want temporarily unavailable and not signed out", err)
	}
	if _, ok := errors.AsType[*Error](err); ok {
		t.Fatalf("%v reads as an API answer to the caller's own request", err)
	}
}

func TestASleepInTheMiddleOfARefreshIsRecovered(t *testing.T) {
	for _, asleep := range []time.Duration{40 * time.Second, 47 * time.Second, 10 * time.Minute, 5 * 24 * time.Hour} {
		for _, kind := range []string{"answer lost", "request lost", "asleep before sending"} {
			t.Run(asleep.String()+" "+kind, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					srv := newRotationServer()
					c := startProcess(t, signedInDir(t, expiredPair()), &faultyTransport{srv: srv, faults: []fault{{kind, asleep}}})
					if err := c.Refresh(t.Context()); err != nil {
						if kind != "asleep before sending" {
							requireUnavailable(t, err)
						}
						if errors.Is(err, auth.ErrNotLoggedIn) {
							t.Fatalf("signed out by a sleep: %v", err)
						}
						if err := c.Refresh(t.Context()); err != nil {
							t.Fatalf("the refresh after the wake: %v", err)
						}
					}
					requireRecovered(t, srv, c)
				})
			})
		}
	}
}

func TestALateDuplicateLeavesTheStoredPairUsable(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		srv := newRotationServer()
		srv.expiresIn = 30
		c := startProcess(t, signedInDir(t, expiredPair()), &faultyTransport{srv: srv, faults: []fault{{kind: "answer lost"}}})
		if err := c.Refresh(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got := storedPair(t, c); got.RefreshToken != "refresh-1" {
			t.Fatalf("stored %s after a lost answer, want the refresh-1 it carried", got.RefreshToken)
		}
		srv.serve(httptest.NewRecorder(), tokenPath, tokenRequest{RefreshToken: "refresh-0"}, "")
		time.Sleep(time.Minute)

		if err := c.Refresh(t.Context()); err != nil {
			t.Fatalf("the refresh after a late duplicate: %v", err)
		}
		if got := storedPair(t, c); got.RefreshToken != "refresh-2" {
			t.Fatalf("stored %s, want refresh-2", got.RefreshToken)
		}
		requireRecovered(t, srv, c)
	})
}

func TestAKilledRefreshIsRecoveredByTheNextProcess(t *testing.T) {
	for _, kind := range []string{"killed before the answer", "killed after the answer"} {
		for _, later := range []time.Duration{20 * time.Second, 47 * time.Second, 10 * time.Minute, 5 * 24 * time.Hour} {
			t.Run(kind+" "+later.String(), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					srv := newRotationServer()
					dir := signedInDir(t, expiredPair())
					_ = startProcess(t, dir, &faultyTransport{srv: srv, faults: []fault{{kind: kind}}}).Refresh(t.Context())
					time.Sleep(later)
					next := startProcess(t, dir, &faultyTransport{srv: srv})
					if err := next.Refresh(t.Context()); err != nil {
						t.Fatal(err)
					}
					requireRecovered(t, srv, next)
				})
			})
		}
	}
}

func TestStoredMarksAreRecovered(t *testing.T) {
	for name, mark := range map[string]string{
		"written by v0.4.0":                    `"refresh_in_doubt_since":"1999-12-31T20:00:00Z","refresh_in_doubt_for":"` + TokenSHA256("refresh-0") + `"`,
		"written before marks named a token":   `"refresh_in_doubt_since":"1999-12-31T20:00:00Z"`,
		"of a rotation that was never saved":   `"refresh_in_doubt_since":"1970-01-01T00:00:01Z","refresh_in_doubt_for":"` + TokenSHA256("refresh-0") + `"`,
		"in the future after a clock set back": `"refresh_in_doubt_since":"2000-01-03T00:00:00Z","refresh_in_doubt_for":"` + TokenSHA256("refresh-0") + `"`,
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				srv := newRotationServer()
				srv.serve(httptest.NewRecorder(), tokenPath, tokenRequest{RefreshToken: "refresh-0"}, "")
				dir := signedInDir(t, expiredPair())
				raw := `{"default":{"access_token":"access-0","refresh_token":"refresh-0","expires_at":"1999-12-31T19:00:00Z",` +
					`"session_id":"session-test","family_id":"session-test","auth_url":"` + fakeURL + `","user_id":"user-1",` + mark + `}}`
				if err := os.WriteFile(config.CredentialsPath(dir), []byte(raw), 0o600); err != nil {
					t.Fatal(err)
				}
				c := startProcess(t, dir, &faultyTransport{srv: srv})
				if err := c.Refresh(t.Context()); err != nil {
					t.Fatal(err)
				}
				requireRecovered(t, srv, c)
				if n := srv.count(recoverPath); n != 1 {
					t.Fatalf("%d recover requests, want one", n)
				}
			})
		})
	}
}

func TestAMarkOnceLateStaysLate(t *testing.T) {
	for name, tc := range map[string]struct {
		ahead    time.Duration
		restarts bool
	}{"in this process": {ahead: 10 * time.Minute}, "after a restart": {ahead: 10 * time.Minute, restarts: true}, "about to look fresh": {ahead: time.Second}} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				srv := newRotationServer()
				srv.serve(httptest.NewRecorder(), tokenPath, tokenRequest{RefreshToken: "refresh-0"}, "")
				srv.older = true
				cred := expiredPair()
				cred.RefreshInDoubtSince = time.Now().Add(tc.ahead)
				dir := signedInDir(t, cred)
				transport := &faultyTransport{srv: srv}
				c := startProcess(t, dir, transport)
				requireUnavailable(t, c.Refresh(t.Context()))
				for range 60 {
					time.Sleep(20 * time.Second)
					if tc.restarts {
						c = startProcess(t, dir, transport)
					}
					requireUnavailable(t, c.Refresh(t.Context()))
				}
				if n := srv.count(tokenPath); n != 1 {
					t.Fatalf("%d requests on the refresh route, want only the interrupted one: %+v", n, srv.requests)
				}
				srv.older = false
				time.Sleep(time.Hour)
				if err := c.Refresh(t.Context()); err != nil {
					t.Fatal(err)
				}
				requireRecovered(t, srv, c)
			})
		})
	}
}

func TestALateMarkThatCannotBeStoredSendsNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		srv := newRotationServer()
		cred := expiredPair()
		cred.RefreshInDoubtSince = time.Now().Add(time.Hour)
		dir := signedInDir(t, cred)
		c := startProcess(t, dir, &faultyTransport{srv: srv})
		err := auth.Locked(t.Context(), dir, func(tx *auth.Tx) error {
			other := *cred
			other.SessionID = "another-session"
			return c.recoverSignIn(t.Context(), tx, &other)
		})
		requireUnavailable(t, err)
		if len(srv.requests) != 0 {
			t.Fatalf("sent %+v with the late mark unrecorded", srv.requests)
		}
	})
}

func TestTwoLostAnswersInARowAreRecovered(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		srv := newRotationServer()
		c := startProcess(t, signedInDir(t, expiredPair()), &faultyTransport{srv: srv, faults: []fault{
			{"answer lost", 10 * time.Minute}, {"answer lost", 10 * time.Second}}})
		requireUnavailable(t, c.Refresh(t.Context()))
		time.Sleep(time.Hour)
		requireUnavailable(t, c.Refresh(t.Context()))
		if got := storedPair(t, c); got.RefreshToken != "refresh-0" || !got.RefreshInDoubtSince.Equal(spentLongAgo) {
			t.Fatalf("stored %+v, want refresh-0 marked late for good", got)
		}
		time.Sleep(time.Hour)
		if err := c.Refresh(t.Context()); err != nil {
			t.Fatal(err)
		}
		requireRecovered(t, srv, c)
	})
}

func TestOnlyAnEndedSessionEndsTheSignInOnTheRecoverRoute(t *testing.T) {
	page := "<html><body>Bad gateway</body></html>"
	for name, tc := range map[string]struct {
		status int
		body   string
		err    error
		ended  bool
	}{
		"200":                    {status: 200},
		"200 incomplete":         {status: 200, body: `{}`},
		"200 page":               {status: 200, body: page},
		"401 ended":              {status: 401, body: sessionEnded, ended: true},
		"401 ended without code": {status: 401, body: `{"error":{"reason":"SESSION_ENDED","message":"over"}}`, ended: true},
		"401 missing credential": {status: 401, body: missingCredential},
		"401 lost race":          {status: 401, body: `{"error":{"code":"UNAUTHENTICATED","message":"invalid refresh token"}}`},
		"401 replaced":           {status: 401, body: replacedAnswer, ended: true},
		"403 replaced":           {status: 403, body: replacedAnswer},
		"401 retired":            {status: 401, body: `{"error":{"code":"UNAUTHENTICATED","reason":"SIGN_IN_RETIRED","message":"retired"}}`},
		"401 text":               {status: 401, body: "Unauthorized\n"},
		"400":                    {status: 400, body: `{"error":{"code":"INVALID_ARGUMENT","message":"bad"}}`},
		"403":                    {status: 403, body: `{"error":{"code":"PERMISSION_DENIED","message":"malformed credential"}}`},
		"403 claiming the end":   {status: 403, body: sessionEnded},
		"404":                    {status: 404, body: `{"error":{"code":"NOT_FOUND","message":"not supported"}}`},
		"404 page":               {status: 404, body: page},
		"409":                    {status: 409, body: supersededAnswer},
		"429":                    {status: 429, body: `{"error":{"code":"TOO_MANY_REQUESTS","message":"slow down"}}`},
		"500":                    {status: 500, body: page},
		"502 page":               {status: 502, body: page},
		"503":                    {status: 503, body: `{"error":{"code":"UNAVAILABLE","message":"try again"}}`},
		"reset":                  {err: errReset},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				cred := expiredPair()
				cred.RefreshInDoubtSince = time.Now().Add(-time.Hour)
				srv := newRotationServer()
				c := startProcess(t, signedInDir(t, cred), roundTripFunc(func(r *http.Request) (*http.Response, error) {
					var body tokenRequest
					data, _ := io.ReadAll(r.Body)
					_ = json.Unmarshal(data, &body)
					answer := httptest.NewRecorder()
					srv.serve(answer, r.URL.Path, body, r.Header.Get("Authorization"))
					if tc.err != nil {
						return nil, tc.err
					}
					if tc.body != "" {
						answer = httptest.NewRecorder()
						answer.WriteHeader(tc.status)
						_, _ = io.WriteString(answer, tc.body)
					}
					return answer.Result(), nil
				}))
				err := c.Refresh(t.Context())
				if got := srv.requests; len(got) != 1 || got[0].path != recoverPath || got[0].token != "refresh-0" ||
					got[0].grant != "refresh_token" || got[0].bearer != "" {
					t.Fatalf("sent %+v, want one recover request with no bearer", got)
				}
				switch {
				case tc.ended:
					if !errors.Is(err, auth.ErrNotLoggedIn) || errors.Is(err, ErrSignInUnavailable) {
						t.Fatalf("err = %v, want signed out", err)
					}
					if _, err := auth.LoadCredential(c.dir, config.DefaultProfile); !errors.Is(err, auth.ErrNotLoggedIn) {
						t.Fatalf("the ended sign-in is still stored: %v", err)
					}
				case tc.status == 200 && tc.body == "":
					if err != nil {
						t.Fatal(err)
					}
					requireRecovered(t, srv, c)
				default:
					requireUnavailable(t, err)
					got := storedPair(t, c)
					if got.RefreshToken != "refresh-0" || !got.RefreshInDoubtSince.Equal(spentLongAgo) || !got.RetiredAt.IsZero() {
						t.Fatalf("stored %+v, want the sign-in kept and marked late for good", got)
					}
				}
			})
		})
	}
}

func TestTwoProcessesWakingTogetherRecoverOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		srv := newRotationServer()
		cred := expiredPair()
		cred.RefreshInDoubtSince = time.Now().Add(-time.Hour)
		dir := signedInDir(t, cred)
		a, b := startProcess(t, dir, &faultyTransport{srv: srv}), startProcess(t, dir, &faultyTransport{srv: srv})
		var wg sync.WaitGroup
		for _, c := range []*Client{a, b} {
			wg.Go(func() {
				if err := c.Refresh(context.Background()); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		requireRecovered(t, srv, a)
		requireRecovered(t, srv, b)
		if len(srv.requests) != 1 {
			t.Fatalf("sent %+v, want one recover request between them", srv.requests)
		}
	})
}

func TestATokenAnotherProcessRecoveredIsAdopted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		srv := newRotationServer()
		dir := signedInDir(t, expiredPair())
		asleep := startProcess(t, dir, &faultyTransport{srv: srv, always: &fault{kind: "503"}})
		requireUnavailable(t, asleep.Refresh(t.Context()))
		time.Sleep(time.Hour)
		other := startProcess(t, dir, &faultyTransport{srv: srv})
		if err := other.Refresh(t.Context()); err != nil {
			t.Fatal(err)
		}
		requireUnavailable(t, asleep.pauseRenewal("refresh-0", errReset))
		if err := asleep.Refresh(t.Context()); err != nil {
			t.Fatalf("the process with the older token: %v", err)
		}
		requireRecovered(t, srv, asleep)
		if err := asleep.renewalPaused("refresh-0"); err != nil {
			t.Fatalf("kept the obsolete token's pause after adopting a new pair: %v", err)
		}
		if len(srv.requests) != 1 {
			t.Fatalf("sent %+v, want only the other process's request", srv.requests)
		}
	})
}

func TestARecoveryThatLostARaceTakesTheStoredPair(t *testing.T) {
	for name, answer := range map[string]struct {
		status int
		body   string
	}{"replaced": {401, replacedAnswer}, "401": {401, `{"error":{"code":"UNAUTHENTICATED","message":"invalid refresh token"}}`}, "409": {409, supersededAnswer}} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				cred := expiredPair()
				cred.RefreshInDoubtSince = time.Now().Add(-time.Hour)
				dir := signedInDir(t, cred)
				requests := 0
				c := startProcess(t, dir, roundTripFunc(func(*http.Request) (*http.Response, error) {
					requests++
					won, _ := json.Marshal(map[string]*auth.Credential{config.DefaultProfile: {AccessToken: "access-won", RefreshToken: "refresh-won",
						ExpiresAt: time.Now().Add(time.Hour), SessionID: "session-test", AuthURL: fakeURL, UserID: "user-1"}})
					if err := os.WriteFile(config.CredentialsPath(dir), won, 0o600); err != nil {
						return nil, err
					}
					lost := httptest.NewRecorder()
					lost.WriteHeader(answer.status)
					_, _ = io.WriteString(lost, answer.body)
					return lost.Result(), nil
				}))
				if err := c.Refresh(t.Context()); err != nil {
					t.Fatal(err)
				}
				if c.Credential().RefreshToken != "refresh-won" || storedPair(t, c).RefreshToken != "refresh-won" || requests != 1 {
					t.Fatalf("held %+v after %d requests, want the winner's stored pair after one", c.Credential(), requests)
				}
			})
		})
	}
}

func TestAnUnavailableSignInIsNotRetriedHot(t *testing.T) {
	for _, status := range []int{401, 404, 409, 429, 503} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				cred := expiredPair()
				cred.RefreshInDoubtSince = time.Now().Add(-time.Hour)
				dir := signedInDir(t, cred)
				requests := 0
				transport := roundTripFunc(func(*http.Request) (*http.Response, error) {
					requests++
					answer := httptest.NewRecorder()
					answer.WriteHeader(status)
					_, _ = io.WriteString(answer, supersededAnswer)
					return answer.Result(), nil
				})
				startProcess(t, dir, transport)
				for range 360 {
					c, err := New(&config.Config{Dir: dir, ProfileName: config.DefaultProfile, APIURL: fakeURL, AuthURL: fakeURL}, Options{Version: "test"})
					if err != nil {
						t.Fatal(err)
					}
					c.http.Transport = transport
					requireUnavailable(t, c.Refresh(t.Context()))
					time.Sleep(10 * time.Second)
				}
				if requests < 10 || requests > 20 {
					t.Fatalf("%d requests in an hour of asking every ten seconds, want a few that back off to one in five minutes", requests)
				}
			})
		})
	}
}

func TestAPauseEndsWhenTheClockIsSetBack(t *testing.T) {
	c := &Client{dir: t.TempDir()}
	requireUnavailable(t, c.pauseRenewal("refresh-0", errReset))
	requireUnavailable(t, c.renewalPaused("refresh-0"))
	renewalPauses.Lock()
	p := renewalPauses.of[c.pauseKey("refresh-0")]
	p.until = p.until.Add(24 * time.Hour)
	renewalPauses.of[c.pauseKey("refresh-0")] = p
	renewalPauses.Unlock()
	if err := c.renewalPaused("refresh-0"); err != nil {
		t.Fatalf("still paused after the clock went back a day: %v", err)
	}
}

func TestAnUnstoredSignInIsRecoveredToo(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		srv := newRotationServer()
		cred := expiredPair()
		cred.SessionID, cred.AuthURL = "session-test", fakeURL
		c, err := New(&config.Config{Dir: t.TempDir(), APIURL: fakeURL, AuthURL: fakeURL}, Options{Version: "test", Credential: cred})
		if err != nil {
			t.Fatal(err)
		}
		c.http.Transport = &faultyTransport{srv: srv, faults: []fault{{"answer lost", 10 * time.Minute}}}
		requireUnavailable(t, c.Refresh(t.Context()))
		if err := c.Refresh(t.Context()); err != nil {
			t.Fatal(err)
		}
		if c.Credential().RefreshToken != srv.current || srv.reuses != 0 || srv.lateToOld != 0 {
			t.Fatalf("held %+v after %+v", c.Credential(), srv.requests)
		}
	})
}

func TestAnAlreadyInDoubtRefreshWithinBudgetDoesNotSleep(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		srv := newRotationServer()
		mark := time.Now().Add(-5 * time.Second).Round(0)
		cred := expiredPair()
		cred.RefreshInDoubtSince = mark
		dir := signedInDir(t, cred)
		transport := &faultyTransport{srv: srv, always: &fault{kind: "503"}}
		var sent []string
		counting := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			sent = append(sent, r.URL.Path)
			return transport.RoundTrip(r)
		})
		c := startProcess(t, dir, counting)

		before := time.Now()
		requireUnavailable(t, c.Refresh(t.Context()))
		if elapsed := time.Since(before); elapsed >= time.Second {
			t.Fatalf("already-in-doubt refresh slept %v holding the lock, want immediate pause", elapsed)
		}
		if len(sent) != 1 || sent[0] != tokenPath {
			t.Fatalf("sent = %v, want one probe on the refresh route", sent)
		}
		if got := storedPair(t, c); got.RefreshToken != "refresh-0" || !got.RefreshInDoubtSince.Equal(mark) {
			t.Fatalf("stored %+v, want original mark %v preserved", got, mark)
		}
		requireUnavailable(t, c.Refresh(t.Context()))
		if len(sent) != 1 {
			t.Fatalf("immediate retry sent %v, want paused", sent)
		}

		transport.always = nil
		time.Sleep(defaultRetryAfter + time.Second)
		if err := c.Refresh(t.Context()); err != nil {
			t.Fatalf("refresh after pause = %v, want recovery on refresh route", err)
		}
		requireRecovered(t, srv, c)
		if len(sent) != 2 || sent[1] != tokenPath || srv.count(recoverPath) != 0 {
			t.Fatalf("sent = %v, want recovery on the refresh route inside budget", sent)
		}
	})
}

func TestCleanRefreshToleratesSmallBackwardClockSkewButRejectsStoredFutureMark(t *testing.T) {
	started := time.Now()
	slightFuture := started.Add(time.Second).Round(0)
	farFuture := started.Add(time.Minute).Round(0)

	if !(refreshBudget{started: started, first: slightFuture}).open() {
		t.Fatal("clean call rejected a 1s backward wall-clock step within tolerance")
	}
	if _, ok := (refreshBudget{started: started, first: slightFuture}).retryWait(defaultRetryAfter); !ok {
		t.Fatal("clean call retryWait rejected a 1s backward wall-clock step within tolerance")
	}
	if (refreshBudget{started: started, first: farFuture}).open() {
		t.Fatal("clean call accepted a 1m backward clock jump past tolerance")
	}
	if (refreshBudget{started: started, first: slightFuture, resumed: true}).open() {
		t.Fatal("already-in-doubt stored mark in the future was accepted inside budget")
	}
}
