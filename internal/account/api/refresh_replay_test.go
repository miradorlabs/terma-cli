package api

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"os"
	"os/exec"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/config"
)

func answerLostInSleep(script *refreshScript, asleep time.Duration) roundTripFunc {
	return func(r *http.Request) (*http.Response, error) {
		if trace := httptrace.ContextClientTrace(r.Context()); trace != nil && trace.GotConn != nil {
			trace.GotConn(httptrace.GotConnInfo{})
		}
		answer := httptest.NewRecorder()
		script.serve(answer, r)
		if len(script.sent()) == 1 {
			time.Sleep(asleep)
			return nil, &net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET}
		}
		return answer.Result(), nil
	}
}

func TestASleepThatLosesTheRotationKeepsTheSignIn(t *testing.T) {
	for _, asleep := range []time.Duration{10 * time.Minute, 47 * time.Second, 40 * time.Second} {
		t.Run(asleep.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				script := &refreshScript{}
				c := newTestClient(t, "http://auth.test", &auth.Credential{AccessToken: "access-0", RefreshToken: "refresh-0",
					ExpiresAt: time.Now().Add(-time.Hour), UserID: "user-1"}, "")
				c.http.Transport = answerLostInSleep(script, asleep)

				interrupted := c.Refresh(context.Background())
				if script.sent()[0] != "refresh-0" {
					t.Fatalf("presented %v, want refresh-0 sent before the sleep", script.sent())
				}
				_, afterWake := auth.LoadCredential(c.dir, config.DefaultProfile)
				again := c.Refresh(context.Background())
				t.Logf("interrupted refresh = %v; stored after it: %v; asked again = %v", interrupted, afterWake, again)

				asked := len(script.sent()) - 1
				if _, err := auth.LoadCredential(c.dir, config.DefaultProfile); err != nil {
					t.Fatalf("asleep %v: the stored sign-in is gone (%v) after %d requests since wake", asleep, err, asked)
				}
				t.Logf("asleep %v: the sign-in is stored after %d requests since wake", asleep, asked)
			})
		})
	}
}

func TestRefreshUntilKilled(t *testing.T) {
	dir, url := os.Getenv("TERMA_REFRESH_UNTIL_KILLED"), os.Getenv("TERMA_REFRESH_UNTIL_KILLED_URL")
	if dir == "" {
		t.Skip("run only as TestAKillThatLosesTheRotationKeepsTheSignIn's child")
	}
	_ = newTestClientInDir(t, dir, url).Refresh(context.Background())
}

func TestAKillThatLosesTheRotationKeepsTheSignIn(t *testing.T) {
	for _, tc := range []struct {
		name   string
		budget time.Duration
	}{{"past the budget", 200 * time.Millisecond}, {"within the budget", RefreshBudget}} {
		t.Run(tc.name, func(t *testing.T) {
			received, release := make(chan struct{}), make(chan struct{})
			script := &refreshScript{onAnswer: func(n int) {
				if n == 0 {
					close(received)
					<-release
				}
			}}
			srv := httptest.NewServer(http.HandlerFunc(script.serve))
			t.Cleanup(srv.Close)
			t.Cleanup(func() { close(release) })
			dir := t.TempDir()
			if err := config.UpdateFile(dir, func(f *config.File) { f.InsecureStorage = true }); err != nil {
				t.Fatal(err)
			}
			if _, err := auth.SaveCredential(dir, config.DefaultProfile, &auth.Credential{AccessToken: "access-0", RefreshToken: "refresh-0",
				SessionID: "session-test", AuthURL: srv.URL, UserID: "user-1", ExpiresAt: time.Now().Add(-time.Hour)}); err != nil {
				t.Fatal(err)
			}

			child := exec.Command(os.Args[0], "-test.run=^TestRefreshUntilKilled$")
			child.Env = append(os.Environ(), "TERMA_REFRESH_UNTIL_KILLED="+dir, "TERMA_REFRESH_UNTIL_KILLED_URL="+srv.URL)
			if err := child.Start(); err != nil {
				t.Fatal(err)
			}
			select {
			case <-received:
			case <-time.After(20 * time.Second):
				t.Error("the child sent no refresh")
			}
			_ = child.Process.Kill()
			_ = child.Wait()
			marked, err := auth.LoadCredential(dir, config.DefaultProfile)
			if err != nil || marked.RefreshToken != "refresh-0" || marked.RefreshInDoubtSince.IsZero() {
				t.Fatalf("the killed process left %+v, %v; want refresh-0 in doubt", marked, err)
			}

			shortRetries(t, tc.budget, 10*time.Millisecond)
			time.Sleep(300 * time.Millisecond)
			refreshed := newTestClientInDir(t, dir, srv.URL).Refresh(context.Background())
			asked := len(script.sent()) - 1
			if _, err := auth.LoadCredential(dir, config.DefaultProfile); err != nil {
				t.Fatalf("the stored sign-in is gone (%v) after %d requests from the new process, whose refresh = %v", err, asked, refreshed)
			}
			t.Logf("the sign-in is stored after %d requests from the new process, whose refresh = %v", asked, refreshed)
		})
	}
}
