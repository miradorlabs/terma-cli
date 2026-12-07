package cli

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/miradorlabs/terma-cli/internal/account/auth"
	"github.com/miradorlabs/terma-cli/internal/config"
)

func approveBrowserLogin(t *testing.T, r io.Reader, code string) {
	scanner := bufio.NewScanner(r)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if !strings.Contains(line, "/cli/auth?") {
			continue
		}
		u, err := url.Parse(line)
		if err != nil {
			t.Error(err)
			return
		}
		q := u.Query()
		cb := "http://127.0.0.1:" + q.Get("port") + "/callback?" + url.Values{"state": {q.Get("state")}, "code": {code}}.Encode()
		resp, err := http.Get(cb)
		if err != nil {
			t.Error(err)
			return
		}
		_ = resp.Body.Close()
		break
	}
	_, _ = io.Copy(io.Discard, r)
}

func TestRefusedBrowserSignInRevokesTheSessionAndWritesNothing(t *testing.T) {
	for _, tc := range []struct {
		name string
		orgs []organization
		org  orgRef
		proj string
		want string
	}{
		{name: "no personal workspace", orgs: []organization{orgB()}, want: "Nothing was set up."},
		{name: "wrong organization", org: parseOrgRef(orgB().ID), want: "is not your personal organization"},
		{name: "wrong project", proj: projectsIn(orgB().ID)[0].ID, want: "is not your personal workspace's project"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeAuth(t)
			authSandbox(t, f)
			if tc.orgs != nil {
				f.orgs = tc.orgs
			}
			f.mu.Lock()
			f.grants = map[string]fakeGrant{"c1": {user: "u-1"}}
			f.mu.Unlock()

			cfg, err := testApp.loadConfig()
			if err != nil {
				t.Fatal(err)
			}
			cfg.ProjectID = tc.proj
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			pr, pw := io.Pipe()
			done := make(chan struct{})
			go func() { defer close(done); approveBrowserLogin(t, pr, "c1") }()
			cmd := &cobra.Command{}
			cmd.SetContext(ctx)
			cmd.SetOut(io.Discard)
			cmd.SetErr(pw)
			cmd.SetIn(strings.NewReader(""))
			storage := &setupStorage{insecure: true}
			_, _, err = testApp.signIn(cmd, cfg, signInOptions{noBrowser: true, org: tc.org, storage: storage})
			_ = pw.Close()
			<-done

			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("sign-in = %v, want %q", err, tc.want)
			}
			if f.exchanges.Load() != 1 || f.revokes.Load() != 1 {
				t.Fatalf("%d logins, %d revokes; want the one minted session ended", f.exchanges.Load(), f.revokes.Load())
			}
			if _, err := auth.LoadCredential(testApp.dir, config.DefaultProfile); !errors.Is(err, auth.ErrNotLoggedIn) {
				t.Fatalf("a refused sign-in was kept: %v", err)
			}
			if sent := f.installationsSent(); len(sent) != 1 || config.StoredInstallationID(testApp.dir) != "" {
				t.Fatalf("a refused sign-in stored the installation id it sent (%v)", sent)
			}
			if config.InsecureStorage(testApp.dir) {
				t.Fatal("a refused sign-in changed where secrets are kept")
			}
		})
	}
}
