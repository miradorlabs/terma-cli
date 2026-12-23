package api

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"os"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/config"
)

type ruleAnswer struct {
	status        int
	body          string
	retryAfter    string
	beforeConnect func()
	reconnect     func()
	beforeSending time.Duration
	beforeAnswer  func()
}

type ruleTransport struct {
	srv     *rotationServer
	answers []ruleAnswer
	sent    []string
	left    []time.Duration
}

func (r *ruleTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if len(r.sent) >= len(r.answers) {
		r.sent = append(r.sent, req.URL.Path)
		return (&faultyTransport{srv: r.srv}).RoundTrip(req)
	}
	answer := r.answers[len(r.sent)]
	deadline, _ := req.Context().Deadline()
	r.left = append(r.left, time.Until(deadline))
	r.sent = append(r.sent, req.URL.Path)
	if answer.beforeConnect != nil {
		answer.beforeConnect()
	}
	connected := httptrace.ContextClientTrace(req.Context()).GotConn
	connected(httptrace.GotConnInfo{})
	if answer.reconnect != nil {
		answer.reconnect()
		connected(httptrace.GotConnInfo{})
	}
	time.Sleep(answer.beforeSending)
	if _, err := io.ReadAll(req.Body); err != nil {
		return nil, err
	}
	if answer.beforeAnswer != nil {
		answer.beforeAnswer()
	}
	a := httptest.NewRecorder()
	if answer.retryAfter != "" {
		a.Header().Set("Retry-After", answer.retryAfter)
	}
	a.WriteHeader(answer.status)
	_, _ = io.WriteString(a, answer.body)
	return a.Result(), nil
}

func ruleClient(t *testing.T, answers ...ruleAnswer) (*Client, *ruleTransport) {
	t.Helper()
	transport := &ruleTransport{srv: newRotationServer(), answers: answers}
	return startProcess(t, signedInDir(t, expiredPair()), transport), transport
}

func requireSent(t *testing.T, transport *ruleTransport, want ...string) {
	t.Helper()
	if strings.Join(transport.sent, " ") != strings.Join(want, " ") {
		t.Fatalf("sent %v, want %v", transport.sent, want)
	}
}

func storeAnotherProcessesPair(t *testing.T, c *Client, session string) (restore func()) {
	t.Helper()
	data, err := os.ReadFile(config.CredentialsPath(c.dir))
	if err != nil {
		t.Fatal(err)
	}
	swapped := strings.NewReplacer(`"refresh-0"`, `"refresh-peer"`, `"session-test"`, `"`+session+`"`).Replace(string(data))
	if err := os.WriteFile(config.CredentialsPath(c.dir), []byte(swapped), 0o600); err != nil {
		t.Fatal(err)
	}
	return func() {
		if err := os.WriteFile(config.CredentialsPath(c.dir), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

const refusedAnswer = `{"error":{"code":"UNAUTHENTICATED","message":"invalid refresh token"}}`

func TestARefreshReadsAsActiveOnlyWhileItRuns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		active := false
		c, _ := ruleClient(t, ruleAnswer{status: 503, beforeAnswer: func() { active = RotationActive() }})
		if err := c.Refresh(t.Context()); err != nil {
			t.Fatal(err)
		}
		if !active || RotationActive() {
			t.Fatalf("active %v during the refresh and %v after it", active, RotationActive())
		}
	})
}

func TestACallerThatEndsUnderTheLockSendsNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, transport := ruleClient(t)
		ctx, cancel := context.WithCancel(t.Context())
		err := c.refresh(ctx, func(_, _ *auth.Credential) bool {
			cancel()
			return true
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("refresh = %v, want the caller's end", err)
		}
		requireSent(t, transport)
	})
}

func TestAFailedMarkIsReportedAndSendsNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var c *Client
		var restore func()
		c, transport := ruleClient(t, ruleAnswer{status: 200, beforeConnect: func() { restore = storeAnotherProcessesPair(t, c, "another-session") },
			reconnect: func() { restore() }, beforeAnswer: func() { t.Error("the token was sent after its mark failed") }})
		if err := c.Refresh(t.Context()); err == nil || !strings.Contains(err.Error(), "record the refresh before sending it") {
			t.Fatalf("Refresh = %v, want the failed mark", err)
		}
		requireSent(t, transport, tokenPath)
	})
}

func TestASecondConnectionDoesNotMarkAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var c *Client
		var restore func()
		c, transport := ruleClient(t, ruleAnswer{status: 503, reconnect: func() { restore = storeAnotherProcessesPair(t, c, "another-session") },
			beforeAnswer: func() { restore() }})
		if err := c.Refresh(t.Context()); err != nil {
			t.Fatal(err)
		}
		requireSent(t, transport, tokenPath, tokenPath)
	})
}

func TestADelayPastTheBudgetLeavesTheTokenForRecoveryOnly(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, transport := ruleClient(t, ruleAnswer{status: 503, retryAfter: "420"})
		requireUnavailable(t, c.Refresh(t.Context()))
		if got := storedPair(t, c); !got.RefreshInDoubtSince.Equal(spentLongAgo) {
			t.Fatalf("marked %v, want the token kept for recovery only", got.RefreshInDoubtSince)
		}
		requireSent(t, transport, tokenPath)
	})
	t.Run("a mark that fails is reported", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var c *Client
			c, _ = ruleClient(t, ruleAnswer{status: 503}, ruleAnswer{status: 401, retryAfter: "420", beforeAnswer: func() { storeAnotherProcessesPair(t, c, "another-session") }})
			err := c.Refresh(t.Context())
			requireUnavailable(t, err)
			if !strings.Contains(err.Error(), "record the refresh before sending it") {
				t.Fatalf("Refresh = %v, want the failed mark in it", err)
			}
		})
	})
}

func TestTheRefreshBudget(t *testing.T) {
	const s = time.Second
	for name, tc := range map[string]struct {
		started, first time.Duration
		resumed, open  bool
		retry, send    time.Duration
	}{
		"just started":                    {open: true, retry: 10 * s, send: 50 * s},
		"room for a shorter wait":         {started: 40 * s, first: 40 * s, open: true, retry: 5 * s, send: 10 * s},
		"no margin left":                  {started: 45 * s, first: 45 * s, open: true, send: 5 * s},
		"at the budget":                   {started: 50 * s, first: 50 * s, open: true},
		"past the budget":                 {started: 50*s + 1, first: 50*s + 1, send: -1},
		"marked before this call":         {first: 41 * s, resumed: true, open: true, retry: 4 * s, send: 9 * s},
		"only this call is late":          {started: 51 * s, first: s, send: -1 * s},
		"clock stepped back a little":     {first: -5 * s, open: true, retry: 10 * s, send: 50 * s},
		"clock stepped back too far":      {first: -5*s - 1, send: 50 * s},
		"stored mark in the future":       {first: -1, resumed: true, send: 50 * s},
		"this call started in the future": {started: -1, send: 50 * s},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				now := time.Now()
				b := refreshBudget{started: now.Add(-tc.started), first: now.Add(-tc.first).Round(0), resumed: tc.resumed}
				retry, ok := b.retryWait(10 * s)
				if b.open() != tc.open || retry != tc.retry || ok != (tc.retry > 0) || time.Until(b.sendDeadline()) != tc.send {
					t.Fatalf("open %v, retry %v %v, send within %v; want %+v", b.open(), retry, ok, time.Until(b.sendDeadline()), tc)
				}
			})
		})
	}
	if b := startBudget(time.Time{}); b.resumed || b.first != b.first.Round(0) || !b.first.Equal(b.started) {
		t.Fatalf("%+v, want a wall-clock mark so a clock change shows", b)
	}
}

func TestARetryIsBoundByTheFirstAttempt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cred := expiredPair()
		cred.RefreshInDoubtSince = time.Now().Add(-40 * time.Second).Round(0)
		transport := &ruleTransport{srv: newRotationServer(), answers: []ruleAnswer{{status: 503}}}
		requireUnavailable(t, startProcess(t, signedInDir(t, cred), transport).Refresh(t.Context()))
		if transport.left[0] != 10*time.Second {
			t.Fatalf("%v to answer, want what is left of the first attempt's budget", transport.left[0])
		}
	})
}

func TestASettledTokenLeavesNoPause(t *testing.T) {
	for name, answers := range map[string][]ruleAnswer{"renewed": nil, "refused": {{status: 401, body: refusedAnswer}}} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c, _ := ruleClient(t, answers...)
				requireUnavailable(t, c.pauseRenewal("refresh-0", errReset))
				time.Sleep(defaultRetryAfter)
				if err := c.Refresh(t.Context()); (err == nil) != (answers == nil) {
					t.Fatalf("Refresh = %v", err)
				}
				renewalPauses.Lock()
				_, kept := renewalPauses.of[c.pauseKey("refresh-0")]
				renewalPauses.Unlock()
				if kept {
					t.Fatal("the settled token's pause was kept")
				}
			})
		})
	}
}

func TestAPlainRefusalEndsTheSignInAndKeepsItsCause(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var c *Client
		c, transport := ruleClient(t, ruleAnswer{status: 401, body: refusedAnswer, beforeAnswer: func() { storeAnotherProcessesPair(t, c, "session-test") }})
		err := c.Refresh(t.Context())
		apiErr, ok := errors.AsType[*Error](err)
		if !errors.Is(err, auth.ErrNotLoggedIn) || !ok || apiErr.StatusCode != http.StatusUnauthorized {
			t.Fatalf("Refresh = %v, want signed out by the server's 401", err)
		}
		requireSent(t, transport, tokenPath)
		if got := storedPair(t, c); got.RefreshToken != "refresh-peer" {
			t.Fatalf("stored %s, want the other process's pair untouched", got.RefreshToken)
		}
	})
}

func TestARefreshStaysInDoubtAfterASupersededAnswer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, transport := ruleClient(t, ruleAnswer{status: 409, body: supersededAnswer}, ruleAnswer{status: 401})
		if err := c.Refresh(t.Context()); err != nil {
			t.Fatalf("Refresh = %v, want a retry past the bare 401", err)
		}
		requireSent(t, transport, tokenPath, tokenPath, tokenPath)
		requireRecovered(t, transport.srv, c)
	})
}

func TestATokenHeldBackIsRecoveredOnlyIfItWasInDoubt(t *testing.T) {
	t.Run("first attempt", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			c, transport := ruleClient(t, ruleAnswer{beforeSending: RefreshBudget + time.Second})
			if err := c.Refresh(t.Context()); !errors.Is(err, errPastBudget) {
				t.Fatalf("Refresh = %v, want it held back", err)
			}
			requireSent(t, transport, tokenPath)
			if got := storedPair(t, c); !got.RefreshInDoubtSince.IsZero() {
				t.Fatal("a token that was never sent is marked in doubt")
			}
		})
	})
	t.Run("after an unanswered attempt", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			c, transport := ruleClient(t, ruleAnswer{status: 503}, ruleAnswer{beforeSending: RefreshBudget})
			requireUnavailable(t, c.Refresh(t.Context()))
			requireSent(t, transport, tokenPath, tokenPath)
			if got := storedPair(t, c); !got.RefreshInDoubtSince.Equal(spentLongAgo) {
				t.Fatalf("marked %v, want the token kept for recovery only", got.RefreshInDoubtSince)
			}
		})
	})
}

func TestARefreshInDoubtStopsAtAnAnswerNotWorthRetrying(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, transport := ruleClient(t, ruleAnswer{status: 503}, ruleAnswer{status: 404})
		err := c.Refresh(t.Context())
		if apiErr, ok := errors.AsType[*Error](err); !ok || apiErr.StatusCode != http.StatusNotFound {
			t.Fatalf("Refresh = %v, want the 404", err)
		}
		requireSent(t, transport, tokenPath, tokenPath)
		if got := storedPair(t, c); got.RefreshInDoubtSince.IsZero() {
			t.Fatal("the unanswered attempt's mark was cleared")
		}
	})
}
