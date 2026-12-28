package history

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/account/api"
	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/sendas"
)

const orgNotAccessibleBody = `{"details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"ORG_NOT_ACCESSIBLE"}]}`

func hangUp(w http.ResponseWriter) {
	if hj, ok := w.(http.Hijacker); ok {
		if conn, _, err := hj.Hijack(); err == nil {
			_ = conn.Close()
			return
		}
	}
	w.WriteHeader(http.StatusOK)
}

func withRetryAfter(code int, after string) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		w.Header().Set("Retry-After", after)
		w.WriteHeader(code)
	}
}

func withStatus(code int) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) { w.WriteHeader(code) }
}

func captivePortal(w http.ResponseWriter) {
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("<html>sign in to the network</html>"))
}

func blockPage(code int) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "text/html; charset=UTF-8")
		w.WriteHeader(code)
		_, _ = w.Write([]byte("<!DOCTYPE html><html><body>Blocked by your network</body></html>"))
	}
}

func sendSequence(t *testing.T, steps ...func(http.ResponseWriter)) error {
	t.Helper()
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		i := int(n.Add(1)) - 1
		steps[min(i, len(steps)-1)](w)
	}))
	t.Cleanup(srv.Close)
	tr := &Transport{
		Version: "test", HTTP: srv.Client(), BytesPerSec: 1 << 30, InitialBackoff: time.Millisecond, MaxBackoff: time.Millisecond,
		SignIn: &fakeSignIn{account: "a", tokens: []string{"t1", "t2"}},
		Sleep:  func(ctx context.Context, _ time.Duration) error { return ctx.Err() },
	}
	return tr.NewRoutePacer().Send(context.Background(), SendRequest{Endpoint: srv.URL, ProjectID: "p1", Account: "a", Body: []byte("x")})
}

func repeat(n int, step func(http.ResponseWriter)) []func(http.ResponseWriter) {
	out := make([]func(http.ResponseWriter), n)
	for i := range out {
		out[i] = step
	}
	return out
}

func TestOnlyAllServerFailureRetriesEarnAStrike(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		steps  []func(http.ResponseWriter)
		strike bool
	}{
		{"six 500s", repeat(6, withStatus(http.StatusInternalServerError)), true},
		{"six 408s", repeat(6, withStatus(http.StatusRequestTimeout)), true},
		{"401 refresh then six 500s", append([]func(http.ResponseWriter){withStatus(http.StatusUnauthorized)}, repeat(6, withStatus(http.StatusInternalServerError))...), true},
		{"five hang-ups then a 502", append(repeat(5, hangUp), withStatus(http.StatusBadGateway)), false},
		{"five captive 200s then a 500", append(repeat(5, captivePortal), withStatus(http.StatusInternalServerError)), false},
		{"five 500s, a short 503, then a 500", append(repeat(5, withStatus(http.StatusInternalServerError)), withRetryAfter(http.StatusServiceUnavailable, "1"), withStatus(http.StatusInternalServerError)), false},
		{"five 500s, a short 429, then a 500", append(repeat(5, withStatus(http.StatusInternalServerError)), withRetryAfter(http.StatusTooManyRequests, "1"), withStatus(http.StatusInternalServerError)), false},
		{"six 511s", repeat(6, withStatus(http.StatusNetworkAuthenticationRequired)), false},
		{"long 503", repeat(1, withRetryAfter(http.StatusServiceUnavailable, "3600")), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := sendSequence(t, tc.steps...)
			transErr, ok := errors.AsType[*TransientError](err)
			if !ok {
				t.Fatalf("err = %T %v, want *TransientError", err, err)
			}
			if transErr.strike != tc.strike {
				t.Fatalf("strike = %v for %v, want %v", transErr.strike, err, tc.strike)
			}
		})
	}
}

type wrapReader struct {
	*stubHistorySource
}

func (s *wrapReader) ReadHistory(ctx context.Context, file agents.HistoryFile, opts agents.HistoryReadOptions, emit func(agents.HistorySegment) error) error {
	if err := s.stubHistorySource.ReadHistory(ctx, file, opts, emit); err != nil {
		return errors.New("read " + file.SessionID + ": " + err.Error())
	}
	return nil
}

func assertStillAtTwoStrikes(t *testing.T, r *poisonRig, run int) {
	t.Helper()
	st := r.state()
	if att, ok := attemptsOf(st, "s-01"); !ok || att != maxInProgressFailures-1 || len(st.Failed) != 0 {
		t.Fatalf("run %d: in progress=%v attempts=%d failed=%v, want s-01 untouched at %d strikes", run, ok, att, st.Failed, maxInProgressFailures-1)
	}
}

func TestNeutralFailuresNeverStrikeOrQuarantine(t *testing.T) {
	t.Parallel()
	reply := func(step func(http.ResponseWriter)) poisonReply {
		return func(w http.ResponseWriter, _ string) { step(w) }
	}
	for _, tc := range []struct {
		name  string
		reply poisonReply
		setup func(r *poisonRig)
	}{
		{name: "429 with a long Retry-After", reply: reply(withRetryAfter(http.StatusTooManyRequests, "3600"))},
		{name: "503 with a long Retry-After", reply: reply(withRetryAfter(http.StatusServiceUnavailable, "3600"))},
		{name: "connection dropped", reply: reply(hangUp)},
		{name: "captive portal 200", reply: reply(captivePortal)},
		{name: "511", reply: reply(withStatus(http.StatusNetworkAuthenticationRequired))},
		{name: "403", reply: reply(withStatus(http.StatusForbidden))},
		{name: "404 on both paths", reply: reply(withStatus(http.StatusNotFound))},
		{name: "401 after refresh", reply: reply(withStatus(http.StatusUnauthorized))},
		{name: "organization not accessible", reply: func(w http.ResponseWriter, _ string) {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(orgNotAccessibleBody))
		}},
		{name: "no sign-in token", setup: func(r *poisonRig) { r.opts.Transport.SignIn = &fakeSignIn{account: "acc1"} }},
		{name: "no sign-in token, fail on lost", setup: func(r *poisonRig) {
			r.opts.Transport.SignIn = &fakeSignIn{account: "acc1"}
			r.opts.FailOnSignInLost = true
		}},
		{name: "untyped sign-in check error", setup: func(r *poisonRig) {
			r.opts.Transport.SignIn = &fakeSignIn{account: "acc1"}
			r.opts.FailOnSignInLost = true
			r.opts.CheckSignInLost = func(context.Context, string) error { return errors.New("keychain hiccup") }
		}},
		{name: "server failure on a later chunk after a policy change", reply: reply(withStatus(http.StatusInternalServerError)), setup: func(r *poisonRig) {
			var calls atomic.Int32
			base := r.opts.State
			changed := singleProjectRoutingState(poisonNow, "acc1", "org-a", "project-a", "github.com/org-a/repo-a", false, true)
			r.opts.ReloadState = func() (routing.State, error) {
				if calls.Add(1)%3 == 0 {
					return changed, nil
				}
				return base, nil
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newPoisonRig(t, 1, UploadWorkers, tc.reply)
			if tc.setup != nil {
				tc.setup(r)
			}
			r.seed(func(st *RouteState) { seedStruck(st, "s-01", maxInProgressFailures-1, poisonNow.Add(-47*time.Hour)) })
			for run := 1; run <= 3; run++ {
				if _, err := Upload(context.Background(), r.opts); err != nil {
					t.Fatalf("run %d: %v, want a neutral stop", run, err)
				}
				assertStillAtTwoStrikes(t, r, run)
			}
		})
	}
}

func TestBlockPageLeavesEverySessionToUpload(t *testing.T) {
	t.Parallel()
	for _, code := range []int{
		http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound,
		http.StatusMethodNotAllowed, http.StatusUnavailableForLegalReasons,
	} {
		t.Run(fmt.Sprint(code), func(t *testing.T) {
			t.Parallel()
			r := newPoisonRig(t, 7, 1, func(w http.ResponseWriter, _ string) { blockPage(code)(w) })
			signIn := &fakeSignIn{account: "acc1", tokens: []string{"t1", "t2"}}
			r.opts.Transport.SignIn = signIn
			sum := r.run()
			if len(sum.Failed) != 0 || len(sum.ProjectIssues) != 1 || !sum.ProjectIssues[0].Retryable {
				t.Errorf("behind the page: failed=%d issues=%+v, want nothing set aside and a retryable stop", len(sum.Failed), sum.ProjectIssues)
			}
			if len(signIn.refused) != 0 {
				t.Errorf("the page had the sign-in's token rotated: %v", signIn.refused)
			}
			r.setReply(func(w http.ResponseWriter, _ string) { w.WriteHeader(http.StatusOK) })
			if sum := r.run(); sum.SentSessions != 7 {
				t.Errorf("page gone: sent %d of 7 sessions, %d still failed", sum.SentSessions, len(r.state().Failed))
			}
		})
	}
}

func TestBlockedSessionHoldsUpOnlyItsProjectInTheBackground(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		phase string
		code  int
	}{{RetryPhaseUpload, http.StatusForbidden}, {RetryPhaseHoldings, http.StatusForbidden}, {RetryPhaseHoldings, http.StatusUnauthorized}} {
		t.Run(fmt.Sprint(tc.phase, tc.code), func(t *testing.T) {
			t.Parallel()
			var sentB, blocked atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				holdings := r.URL.Path == aiSessionsHoldingsPath
				project := r.Header.Get(sendas.ProjectHeader)
				if project == "project-a" && holdings == (tc.phase == RetryPhaseHoldings) {
					blocked.Add(1)
					blockPage(tc.code)(w)
					return
				}
				if holdings {
					w.Header().Set("Content-Type", "application/json")
					_, _ = fmt.Fprintf(w, `{"holdings":[],"project_id":%q}`, project)
				} else if project == "project-b" {
					sentB.Add(1)
				}
			}))
			defer srv.Close()
			src := numberedSessions(initTestGitRepo(t, "https://github.com/org-a/app.git"), 2, poisonNow)
			repoB := initTestGitRepo(t, "https://github.com/org-b/secret.git")
			src.segments["s-02"][0].Cwd = repoB
			opts := uploadOpts(t.TempDir(), twoOrgState(poisonNow, false), srv, poisonNow, src)
			retry := &testRetryScheduler{}
			opts.Transport.Retry, opts.Transport.InfiniteOffline = retry, true
			opts.Transport.Sleep = func(ctx context.Context, _ time.Duration) error { return ctx.Err() }
			holdings := batchChecker(srv)
			holdings.ClientFor = func(projectID string) (*api.Client, error) {
				dir := t.TempDir()
				cred := &auth.Credential{AccessToken: "tok", RefreshToken: "ref", SessionID: "s", AuthURL: srv.URL, ExpiresAt: time.Now().Add(time.Hour)}
				if _, err := auth.SaveCredential(dir, config.DefaultProfile, cred); err != nil {
					return nil, err
				}
				return api.New(&config.Config{Dir: dir, ProfileName: config.DefaultProfile, APIURL: srv.URL, AuthURL: srv.URL}, api.Options{Version: "1", ProjectID: projectID})
			}
			holdings.Retry, holdings.InfiniteOffline = retry, true
			opts.Holdings = holdings
			sum, err := Upload(t.Context(), opts)
			if err != nil || sentB.Load() != 1 || blocked.Load() != 1 || len(sum.Failed) != 0 || len(sum.ProjectIssues) != 1 || !sum.ProjectIssues[0].Retryable {
				t.Fatalf("err=%v project-b posts=%d project-a pages=%d failed=%d issues=%+v, want project-b sent and project-a left to a later run after one page", err, sentB.Load(), blocked.Load(), len(sum.Failed), sum.ProjectIssues)
			}
		})
	}
}

func TestFatalSignInErrorsLeaveStrikesAlone(t *testing.T) {
	t.Parallel()
	for name, fatal := range map[string]error{
		"account changed": &AccountChangedError{Err: errors.New("someone else")},
		"sign-in lost":    &SignInLostError{Err: errors.New("gone")},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newPoisonRig(t, 1, UploadWorkers, nil)
			r.opts.Transport.SignIn = &fakeSignIn{account: "acc1"}
			r.opts.FailOnSignInLost = true
			r.opts.CheckSignInLost = func(context.Context, string) error { return fatal }
			r.seed(func(st *RouteState) { seedStruck(st, "s-01", maxInProgressFailures-1, poisonNow.Add(-47*time.Hour)) })
			if _, err := Upload(context.Background(), r.opts); err == nil {
				t.Fatal("upload succeeded, want the fatal sign-in error")
			}
			assertStillAtTwoStrikes(t, r, 1)
		})
	}
	t.Run("sign-in retired", func(t *testing.T) {
		t.Parallel()
		r := newPoisonRig(t, 1, UploadWorkers, func(w http.ResponseWriter, _ string) {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"SIGN_IN_RETIRED"}]}`))
		})
		r.seed(func(st *RouteState) { seedStruck(st, "s-01", maxInProgressFailures-1, poisonNow.Add(-47*time.Hour)) })
		if _, err := Upload(context.Background(), r.opts); !errors.As(err, new(*SignInRetiredError)) {
			t.Fatalf("err = %v, want the retired sign-in", err)
		}
		assertStillAtTwoStrikes(t, r, 1)
	})
	t.Run("state save fails", func(t *testing.T) {
		t.Parallel()
		r := newPoisonRig(t, 1, UploadWorkers, statusFor(http.StatusInternalServerError))
		r.seed(func(st *RouteState) { seedStruck(st, "s-01", maxInProgressFailures-1, poisonNow.Add(-47*time.Hour)) })
		path, err := StatePath(r.stateDir, "acc1", "default", "enr-project-a")
		if err != nil {
			t.Fatal(err)
		}
		dir := filepath.Dir(path)
		if err := os.Chmod(dir, 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
		if _, err := Upload(context.Background(), r.opts); err == nil {
			t.Skip("state directory stayed writable")
		}
		_ = os.Chmod(dir, 0o700)
		assertStillAtTwoStrikes(t, r, 1)
	})
}

func TestWrappingReaderKeepsTypedSendErrors(t *testing.T) {
	t.Parallel()
	t.Run("server failure still strikes", func(t *testing.T) {
		t.Parallel()
		r := newPoisonRig(t, 1, UploadWorkers, statusFor(http.StatusInternalServerError))
		r.opts.Sources = []agents.HistorySource{&wrapReader{r.src}}
		r.seed(func(st *RouteState) { seedStruck(st, "s-01", maxInProgressFailures-1, poisonNow.Add(-47*time.Hour)) })
		if got := newlyFailed(r.run()); len(got) != 1 || got[0] != "s-01" {
			t.Fatalf("newly failed %v, want s-01 set aside through a wrapping reader", got)
		}
	})
	t.Run("organization loss still blocks the organization", func(t *testing.T) {
		t.Parallel()
		r := newPoisonRig(t, 1, UploadWorkers, func(w http.ResponseWriter, _ string) {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(orgNotAccessibleBody))
		})
		r.opts.Sources = []agents.HistorySource{&wrapReader{r.src}}
		var lost atomic.Int32
		r.opts.OnOrgAccessLost = func(string, string, map[string]int64, time.Time) { lost.Add(1) }
		sum := r.run()
		if lost.Load() != 1 || sum.SkippedSessions[SkipOrgAccessLost] != 1 || len(sum.Failed) != 0 {
			t.Fatalf("org lost callbacks=%d skipped=%v failed=%+v, want the organization blocked and nothing failed", lost.Load(), sum.SkippedSessions, sum.Failed)
		}
	})
}

func TestCancelRacingTheLastServerFailureLeavesStrikesAlone(t *testing.T) {
	t.Parallel()
	for _, deadline := range []bool{false, true} {
		t.Run(fmt.Sprintf("deadline=%v", deadline), func(t *testing.T) {
			t.Parallel()
			var ctx context.Context
			var cancel context.CancelFunc
			if deadline {
				ctx, cancel = context.WithTimeout(context.Background(), 3*time.Second)
			} else {
				ctx, cancel = context.WithCancel(context.Background())
			}
			defer cancel()
			var posts atomic.Int32
			r := newPoisonRig(t, 1, UploadWorkers, func(w http.ResponseWriter, _ string) {
				if posts.Add(1) == 6 {
					if !deadline {
						cancel()
					}
					<-ctx.Done()
				}
				w.WriteHeader(http.StatusInternalServerError)
			})
			r.opts.Sources = []agents.HistorySource{&wrapReader{r.src}}
			r.seed(func(st *RouteState) { seedStruck(st, "s-01", maxInProgressFailures-1, poisonNow.Add(-47*time.Hour)) })
			_, err := Upload(ctx, r.opts)
			if !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("err = %v, want the caller's cancel", err)
			}
			if got := posts.Load(); got < 6 {
				t.Fatalf("%d posts before the cancel, want the sixth failing post in flight", got)
			}
			assertStillAtTwoStrikes(t, r, 1)
		})
	}
}
