package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/config"
)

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
